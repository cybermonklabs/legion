export const calibrationLengths = [4, 8, 12, 16, 20, 24];
export const calibrationHourMs = 3_600_000;

export interface Counts {
  events: number;
  total: number;
}

export interface Calibration {
  measure: string;
  form: "before_after" | "two_selections";
  hours: number;
  multiplier: number | null;
  false_alarm: Counts | null;
  detection: Counts | null;
  reason: string | null;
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

function fit(pairs: readonly ObservedPair[]): number | null {
  const scores = pairs.flatMap(({ unchanged }) => (unchanged === null ? [] : [unchanged]));
  if (scores.length === 0) return null;
  scores.sort((a, b) => a - b);
  const allowed = Math.floor(scores.length / 20);
  const threshold = scores.at(-allowed - 1);
  return threshold === undefined ? null : Math.max(1, threshold);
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
      return {
        experiment,
        multiplier,
        pairs: test.length,
        false_alarm: multiplier === null ? null : count(test, "unchanged", multiplier),
        detection: multiplier === null ? null : count(test, "doubled", multiplier),
        unchanged_exclusions: exclusions(test, "unchanged"),
        doubled_exclusions: exclusions(test, "doubled"),
      };
    });
    let falseAlarm: Counts | null = null;
    const detectionCounts = { events: 0, total: 0 };
    let nullTotal = 0;
    for (const fold of folds) {
      const { false_alarm: rate, detection } = fold;
      if (rate !== null) {
        nullTotal += rate.total;
        if (
          falseAlarm === null ||
          rate.events * falseAlarm.total > falseAlarm.events * rate.total
        ) {
          falseAlarm = rate;
        }
      }
      if (detection !== null) {
        detectionCounts.events += detection.events;
        detectionCounts.total += detection.total;
      }
    }
    const detection = detectionCounts.total === 0 ? null : detectionCounts;
    let reason: string | null = null;
    if (falseAlarm !== null && falseAlarm.events * 20 > falseAlarm.total) {
      reason = "A held-out experiment exceeded the 5% false-alarm limit.";
    } else if (detection !== null && detection.events * 2 < detection.total) {
      reason = "The held-out calibration detected fewer than half of the doubled shares.";
    } else if (
      folds.length < 2 ||
      nullTotal < 20 ||
      detectionCounts.total < 20 ||
      folds.some((fold) => fold.false_alarm === null || fold.detection === null)
    ) {
      reason = "Too few observed period pairs could be judged across all held-out experiments.";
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
      folds,
    };
  });
}
