import { iso } from "../../../selection";
import type { Work, WorkValidation } from "./contract";

const day = 86_400_000;
/** The test holds out issues whose first open record arrived in these days before the cut. */
export const testDays = 14;
const minimumTraining = 10;
/** The share of finishes a range is meant to hold. */
export const targetCoverage = 0.8;
/** The least share of counted test issues that must finish inside their range for a date to show. */
export const minimumCoverage = 0.7;
/** The least counted test issues that must have finished for a date to show. */
export const minimumSample = 20;
/** Every reason for no date starts with this, so the page states it as one line. */
export const noDate = "No date: ";
const method =
  "The method counts from the event time of the issue's first open record. The range runs from the 10th to the 90th percentile of earlier open-to-done times in the same project and type label. The method needs 10 earlier times.";
const outcome = "The first Dispatch record of the issue as done. This is not delivery.";
const count = new Intl.NumberFormat("en-GB").format;

export type ForecastInterval = { from: number; to: number };
/** One issue at the read's cut: its first open record by arrival and its first done record by event time. */
export type StudyRow = {
  key: string;
  /** Project and type label. Only finishes in the same stratum train a range. */
  stratum: string;
  startAt: number;
  /** Arrival of the first open record. A forecast made then can use only records that arrived before it. */
  forecastAt: number;
  finishAt: number | null;
  finishObservedAt: number | null;
};
type Duration = { knownAt: number; duration: number };

export function fitInterval(durations: readonly number[], start: number): ForecastInterval | null {
  if (durations.length < minimumTraining) return null;
  const sorted = durations.toSorted((left, right) => left - right);
  const quantile = (p: number) => {
    const rank = (sorted.length - 1) * p;
    const [lower = 0, upper = lower] = sorted.slice(Math.floor(rank), Math.ceil(rank) + 1);
    return lower + (upper - lower) * (rank % 1);
  };
  const tail = (1 - targetCoverage) / 2;
  return { from: start + Math.round(quantile(tail)), to: start + Math.round(quantile(1 - tail)) };
}

function durationsByStratum(rows: readonly StudyRow[]) {
  const strata = new Map<string, Duration[]>();
  for (const { stratum, startAt, forecastAt, finishAt, finishObservedAt } of rows) {
    if (finishAt === null || finishObservedAt === null || finishAt < startAt) continue;
    const item = { knownAt: Math.max(forecastAt, finishObservedAt), duration: finishAt - startAt };
    const items = strata.get(stratum);
    if (items) items.push(item);
    else strata.set(stratum, [item]);
  }
  return strata;
}

/**
 * Tests the method on held-out issues: those whose first open record arrived in the `testDays`
 * days before the cut. Forecast data alone decides which of them count, before any outcome is
 * read: an issue counts once its range ended before the cut. A counted issue is covered when it
 * finished inside its range, both ends included, and a miss when it finished outside its range or
 * is still open. An issue abstains when the method gives it no range or its outcome was recorded
 * before its forecast. An issue whose range has not ended is censored, finished or not, so a fast
 * finish cannot count before a slow one can.
 */
export function scoreStudy(rows: readonly StudyRow[], to: number): WorkValidation {
  const testFrom = to - testDays * day;
  const strata = durationsByStratum(rows);
  const trained = new Map<string, number>();
  let finished = 0;
  let overdue = 0;
  let covered = 0;
  let abstained = 0;
  let censored = 0;
  for (const row of rows) {
    if (row.forecastAt < testFrom || row.forecastAt >= to) continue;
    const training = (strata.get(row.stratum) ?? [])
      .filter(({ knownAt }) => knownAt < row.forecastAt)
      .map(({ duration }) => duration);
    const outcomeKnown =
      Math.min(row.finishAt ?? Infinity, row.finishObservedAt ?? Infinity) < row.forecastAt;
    const interval = outcomeKnown ? null : fitInterval(training, row.startAt);
    if (interval === null) {
      abstained++;
      continue;
    }
    if (interval.to >= to) {
      censored++;
      continue;
    }
    if (row.finishAt === null) overdue++;
    else {
      finished++;
      if (row.finishAt >= interval.from && row.finishAt <= interval.to) covered++;
    }
    trained.set(row.stratum, Math.max(trained.get(row.stratum) ?? 0, training.length));
  }
  return {
    method,
    outcome,
    targetCoverage,
    minimumCoverage,
    minimumSample,
    testFrom: iso(testFrom),
    testTo: iso(to),
    training: trained.values().reduce((total, count) => total + count, 0),
    finished,
    overdue,
    sample: finished + overdue,
    covered,
    coverage: finished + overdue ? covered / (finished + overdue) : null,
    abstained,
    censored,
  };
}

/** Ranges for the named issues from every finish in their strata at the read's cut. */
export function rangesAtCut(rows: readonly StudyRow[], keys: readonly string[]) {
  const strata = durationsByStratum(rows);
  const starts = new Map(rows.map((row) => [row.key, row]));
  const fits = new Map<string, ForecastInterval | null>();
  const ranges = new Map<string, ForecastInterval>();
  for (const key of keys) {
    const row = starts.get(key);
    if (!row) continue;
    let fit = fits.get(row.stratum);
    if (fit === undefined) {
      fit = fitInterval(
        (strata.get(row.stratum) ?? []).map(({ duration }) => duration),
        0
      );
      fits.set(row.stratum, fit);
    }
    if (fit) ranges.set(key, { from: row.startAt + fit.from, to: row.startAt + fit.to });
  }
  return ranges;
}

/** Whether a held-out test meets the minimum number of finished issues and the minimum coverage. */
export function forecastGatePassed({ finished, coverage }: WorkValidation) {
  return finished >= minimumSample && coverage !== null && coverage >= minimumCoverage;
}

/**
 * The forecast, or the one line that says why no date shows. The coverage reads in whole
 * percent, rounded down, so it never reads as the minimum it misses.
 */
export function decideForecast(
  validation: WorkValidation,
  dated: number
): NonNullable<Work["forecast"]> {
  const { finished, overdue, sample, covered } = validation;
  let reason: string;
  if (finished < minimumSample)
    reason = `${noDate}only ${count(finished)} ${finished === 1 ? "past issue" : "past issues"} finished in the test${overdue ? `, and ${count(overdue)} more ${overdue === 1 ? "is" : "are"} still open after the predicted range` : ""}; it needs ${minimumSample}.`;
  else if (!forecastGatePassed(validation))
    reason = `${noDate}in the test, ${count(covered)} of ${count(sample)} past issues (${Math.floor((100 * covered) / sample)}%) finished inside the predicted range; it needs ${minimumCoverage * 100}%.`;
  else if (dated === 0)
    reason = `${noDate}no open issue in this selection has ${minimumTraining} earlier finishes of the same project and type label.`;
  else return { status: "available", reason: null, validation, dated };
  return { status: "unavailable", reason, validation };
}
