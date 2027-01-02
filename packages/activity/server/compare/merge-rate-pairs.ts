/**
 * Observed period pairs for the calibration of the merge rate, merged pull requests per agent hour.
 * Each pair is two windows of one experiment's recorded clock hours, scored by the comparison
 * itself: the score is the merge rate's |difference| / spread that `compare` gives for the pair, so
 * the calibration fits the multiplier of the same spread that a verdict uses. The doubled case
 * doubles the compared selection's merges in every hour.
 */
import { calibrationLengths, type ObservedPair } from "./calibration";
import {
  compare,
  design,
  mergeRate,
  type Selection,
  type SourceNumber,
  type WindowNumbers,
} from "./method";

const hourMs = 3_600_000;

/** One recorded clock hour of an experiment: its agent work in ms and its merged pull requests. */
export interface RecordedHour {
  workMs: number;
  merges: number;
}

/** An experiment's consecutive recorded clock hours, the first starting at `first` (UTC ms). */
export interface RecordedRun {
  experiment: string;
  first: number;
  hours: readonly RecordedHour[];
}

/**
 * An experiment's hourly table as a run: a header that names `hour`, `work_ms` and `merges`, then
 * one row for each consecutive clock hour, `hour` in RFC 3339. Refuses a table that skips, repeats
 * or misplaces an hour, or whose counts are not whole numbers of 0 or more.
 */
export function recordedRun(experiment: string, table: string): RecordedRun {
  const [header, ...lines] = table.trimEnd().split("\n");
  const names = header?.split("\t") ?? [];
  const [hourAt, workAt, mergesAt] = ["hour", "work_ms", "merges"].map((n) => names.indexOf(n));
  if (
    hourAt === undefined ||
    workAt === undefined ||
    mergesAt === undefined ||
    [hourAt, workAt, mergesAt].includes(-1)
  )
    throw new Error(`The hourly table of ${experiment} lacks hour, work_ms or merges.`);
  const count = (cell: string | undefined, row: number) => {
    const n = /^\d+$/.test(cell ?? "") ? Number(cell) : Number.NaN;
    if (!Number.isSafeInteger(n))
      throw new Error(
        `The hourly table of ${experiment} has a count that is not a whole number of 0 or more at row ${row}.`
      );
    return n;
  };
  const hours: RecordedHour[] = [];
  let first: number | null = null;
  for (const [i, line] of lines.entries()) {
    const cells = line.split("\t");
    const at = Date.parse(cells[hourAt] ?? "");
    first ??= at;
    if (!Number.isSafeInteger(at) || at % hourMs !== 0 || at !== first + i * hourMs)
      throw new Error(
        `The hourly table of ${experiment} skips or misplaces the hour at row ${i + 2}.`
      );
    hours.push({ workMs: count(cells[workAt], i + 2), merges: count(cells[mergesAt], i + 2) });
  }
  if (first === null) throw new Error(`The hourly table of ${experiment} has no hour.`);
  return { experiment, first, hours };
}

const unread = (what: string): SourceNumber => ({
  value: null,
  unknown: `The merge-rate calibration does not read ${what}.`,
  short: null,
});

function windowOf(run: RecordedRun, start: number, length: number, factor: number): WindowNumbers {
  let workMs = 0;
  let merges = 0;
  for (const hour of run.hours.slice(start, start + length)) {
    workMs += hour.workMs;
    merges += hour.merges * factor;
  }
  return {
    from: run.first + start * hourMs,
    to: run.first + (start + length) * hourMs,
    points: unread("the grader's point theorems"),
    functions: unread("the grader's proved functions"),
    usd: unread("model cost"),
    merges: { value: merges, unknown: null, short: null },
    openMs: unread("agent time"),
    parts: { ms: new Map([["work", { value: workMs, unknown: null }]]), short: null },
    tools: { ms: new Map(), unknown: null, short: null },
    roleWork: { ms: new Map(), short: null },
  };
}

function selectionOf(run: RecordedRun, start: number, length: number, factor: number): Selection {
  const quarter = length / 4;
  return {
    ref: run.experiment,
    whole: windowOf(run, start, length, factor),
    periods: [0, 1, 2, 3].map((k) => windowOf(run, start + k * quarter, quarter, factor)),
  };
}

const uncalibrated = { ...design, calibration: [] };

function score(
  run: RecordedRun,
  a: number,
  b: number,
  length: number,
  form: ObservedPair["form"],
  factor: number
): { value: number | null; reason: string | null } {
  const result = compare(
    {
      baseline: selectionOf(run, a, length, 1),
      compared: selectionOf(run, b, length, factor),
      changeAt: form === "before_after" ? run.first + b * hourMs : null,
    },
    uncalibrated
  );
  const m = result.measures.find((measure) => measure.measure === mergeRate);
  if (m === undefined) throw new Error("The comparison gave no merge rate.");
  const reason =
    m.baseline_reason ??
    m.compared_reason ??
    m.spread_reason ??
    (m.spread === 0 ? "The spread is 0." : null);
  if (reason !== null) return { value: null, reason };
  if (m.difference === null || m.spread === null)
    throw new Error("The comparison gave a merge rate with no difference or spread and no reason.");
  return { value: Math.abs(m.difference) / m.spread, reason: null };
}

/**
 * Every observed pair of `run` at each of `lengths` (the calibration lengths unless given): two
 * selections of equal length that do not overlap (`two_selections`), and adjacent ones
 * (`before_after`, the change at their border). Each pair costs two comparisons, so a test that
 * reads one length passes only that one.
 */
export function* mergeRatePairs(
  run: RecordedRun,
  lengths: readonly number[] = calibrationLengths
): Generator<ObservedPair> {
  for (const hour of run.hours) {
    if (!(Number.isFinite(hour.workMs) && hour.workMs >= 0 && Number.isSafeInteger(hour.merges)))
      throw new Error(`A recorded hour of ${run.experiment} has invalid work or merges.`);
    if (hour.merges < 0)
      throw new Error(`A recorded hour of ${run.experiment} has negative merges.`);
  }
  for (const length of lengths) {
    const starts = run.hours.length - length + 1;
    for (let a = 0; a + length < starts; a++) {
      for (let b = a + length; b < starts; b++) {
        const forms: ObservedPair["form"][] =
          b === a + length ? ["two_selections", "before_after"] : ["two_selections"];
        for (const form of forms) {
          const unchanged = score(run, a, b, length, form, 1);
          const doubled = score(run, a, b, length, form, 2);
          yield {
            experiment: run.experiment,
            measure: mergeRate,
            form,
            baseline: [run.first + a * hourMs, run.first + (a + length) * hourMs],
            compared: [run.first + b * hourMs, run.first + (b + length) * hourMs],
            unchanged: unchanged.value,
            doubled: doubled.value,
            unchanged_reason: unchanged.reason,
            doubled_reason: doubled.reason,
          };
        }
      }
    }
  }
}
