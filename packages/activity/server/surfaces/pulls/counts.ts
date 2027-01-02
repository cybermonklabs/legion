import { failedOutcomes, unfinishedJobStatuses } from "./contract";

/** The SQL list of `failedOutcomes`. */
export const failed = failedOutcomes.map((outcome) => `'${outcome}'`).join(", ");
const unfinishedJobs = unfinishedJobStatuses.map((status) => `'${status}'`).join(", ");

/**
 * One form of a row of `pulls_event`, as SQL over the row's alias: its event time `time`, the time
 * it becomes visible (`start`) and stops (`stop`, null for never), its `receipt` and `outcome`,
 * and when the row has it (`has`). `known` is 1 for the row's own form and 0 for an unknown
 * version. A `keyed` form's event time is the primary key's `timeline`. `undated` lists the
 * values of `undated` its rows can have.
 */
export type Form = {
  known: 0 | 1;
  keyed: boolean;
  undated: readonly (0 | 1)[];
  time: string;
  start: string;
  stop: string;
  receipt: string;
  outcome: string;
  has: string;
};

/**
 * The forms of row `e`. `own` is the kept receipt, visible from `visible` until `until`. The store
 * keeps only the newest status of a workflow attempt or job, so a row with `unknown_from` also has
 * an unknown version, with no outcome. `atStart` has event time `unknown_from` and is visible from
 * then until `visible`; its start stands for its receipt. `atNativeTime` has the native time
 * `timeline` as its event time when that differs, visible from the later of the two until
 * `visible`: the row that the store held at a cutoff can carry the native time only when the
 * native time is at or before that cutoff.
 */
export const formsOf = (e: string): Record<"own" | "atStart" | "atNativeTime", Form> => ({
  own: {
    known: 1,
    keyed: true,
    undated: [0, 1],
    time: `${e}.timeline`,
    start: `${e}.visible`,
    stop: `${e}.until`,
    receipt: `${e}.received`,
    outcome: `${e}.outcome`,
    has: `(${e}.until IS NULL OR ${e}.visible < ${e}.until)`,
  },
  atStart: {
    known: 0,
    keyed: false,
    undated: [0, 1],
    time: `${e}.unknown_from`,
    start: `${e}.unknown_from`,
    stop: `coalesce(${e}.unknown_until, ${e}.visible)`,
    receipt: `${e}.unknown_from`,
    outcome: "NULL",
    has: `${e}.unknown_from < coalesce(${e}.unknown_until, ${e}.visible)`,
  },
  atNativeTime: {
    known: 0,
    keyed: true,
    undated: [0],
    time: `${e}.timeline`,
    start: `max(${e}.unknown_from, ${e}.timeline)`,
    stop: `coalesce(${e}.unknown_until, ${e}.visible)`,
    receipt: "NULL",
    outcome: "NULL",
    has: `${e}.undated = 0 AND ${e}.timeline != ${e}.unknown_from
      AND max(${e}.unknown_from, ${e}.timeline) < coalesce(${e}.unknown_until, ${e}.visible)
      AND (${e}.kind != 'job' OR ${e}.available_at IS NULL OR ${e}.outcome IN (${unfinishedJobs}))`,
  },
});

/** Whether form `f` is visible at cutoff `$observed`. */
export const visibleAt = (f: Form) =>
  `(${f.has} AND ${f.start} <= $observed AND (${f.stop} IS NULL OR ${f.stop} > $observed))`;

/** Whether row `e` is visible as itself (`formsOf(e).own`) at the cutoff. */
export const knownAt = (e: string) => visibleAt(formsOf(e).own);

/**
 * Whether row `e`, visible as itself at the cutoff, is a finding: a change request, or a workflow
 * attempt or job with an outcome in `failedOutcomes`.
 */
export const findingAt = (e: string) => `(${knownAt(e)}
  AND ((${e}.kind = 'decision' AND ${e}.outcome = 'changes_requested')
    OR (${e}.kind IN ('attempt', 'job') AND ${e}.outcome IN (${failed}))))`;

/**
 * Whether row `e`'s unknown version is visible at the cutoff at its start (`formsOf(e).atStart`).
 * Its unknown version at its native time is visible only while this one is.
 */
export const unknownAt = (e: string) => visibleAt(formsOf(e).atStart);

/**
 * The form of row `e` visible at the cutoff: `<form>`, `outcome` and `receivedAt` columns. An
 * unknown version has no outcome, and its `receivedAt` is the receipt of the row the store kept.
 */
export const formAt = (
  e: string,
  form = "form"
) => `CASE WHEN ${e}.visible <= $observed THEN ${e}.kind
      ELSE ${e}.kind || '_unknown' END AS ${form},
    CASE WHEN ${e}.visible <= $observed THEN ${e}.outcome END AS outcome,
    ${e}.received AS receivedAt`;

/**
 * Units counted in the activity window, by event time (as `forms`), as filters on a form `f` with
 * columns `kind`, `known` (1 for the row's own form, 0 for its unknown version), `undated` and
 * `outcome`.
 */
export const metrics = [
  ["reviews", "f.known AND f.kind = 'review' AND f.undated = 0"],
  ["decisions", "f.known AND f.kind = 'decision' AND f.undated = 0"],
  [
    "changes_requested",
    "f.known AND f.kind = 'decision' AND f.undated = 0 AND f.outcome = 'changes_requested'",
  ],
  ["attempts", "f.known AND f.kind = 'attempt' AND f.undated = 0"],
  ["requests", "f.known AND f.kind = 'request' AND f.undated = 0"],
  ["attempts_unknown", "NOT f.known AND f.kind = 'attempt' AND f.undated = 0"],
  ["jobs", "f.known AND f.kind = 'job' AND f.undated = 0"],
  ["failed_jobs", `f.known AND f.kind = 'job' AND f.undated = 0 AND f.outcome IN (${failed})`],
  ["jobs_unknown", "f.kind = 'job' AND (NOT f.known OR f.undated = 1)"],
  ["unresolved", "(f.known AND f.kind = 'unresolved') OR f.undated = 1"],
] as const;
export type Metric = (typeof metrics)[number][0];
export type Counts = Record<Metric, number>;

/**
 * The first time a record of each kind is visible: each unit's versions follow one another with
 * no gap from its first one, so a pull request has a record of a kind at every cutoff from this
 * time on. A count with no record at the cutoff is unknown, not zero. An unknown version is a
 * record of its unit.
 */
export const evidence = [
  ["reviews_from", "f.kind = 'review' AND f.undated = 0"],
  ["decisions_from", "f.kind = 'decision' AND f.undated = 0"],
  ["attempts_from", "f.kind IN ('attempt', 'request') AND f.undated = 0"],
  ["jobs_from", "f.kind = 'job' AND f.undated = 0"],
  ["records_from", "1"],
] as const;

/**
 * The records of each coverage source among the events, as filters on a form `f`. An unknown
 * version is a record of its source, and its start stands for its receipt.
 */
export const receiptSources = [
  ["reviews_seen", "f.kind IN ('review', 'decision')"],
  ["attempts_seen", "f.kind IN ('attempt', 'request')"],
  ["jobs_seen", "f.kind = 'job' AND f.id LIKE 'job:%'"],
  ["unresolved_seen", "(f.known AND f.kind = 'unresolved') OR f.undated = 1"],
] as const;
export type ReceiptSource = (typeof receiptSources)[number][0];
export type Receipts = Record<ReceiptSource, number | null>;

/**
 * Every form (as `formsOf`) of the rows of `events` (a source of `pulls_event` rows as `e`): the
 * row's `repo`, `number`, `undated` and `kind`, and the form's event time as `timeline`, `known`,
 * `outcome`, `start`, `stop` and `receipt`.
 */
export const forms = (events = "pulls_event e") =>
  Object.values(formsOf("e"))
    .map(
      (f) => `SELECT e.repo, e.number, e.id, ${f.keyed ? "e.undated" : "0"} AS undated,
        ${f.time} AS timeline, e.kind, ${f.known} AS known,
        ${f.outcome} AS outcome, ${f.start} AS start, ${f.stop} AS stop, ${f.receipt} AS receipt
      FROM ${events} WHERE ${f.has}`
    )
    .join(" UNION ALL ");

/**
 * The width of a cell in event time and in visibility time. Ten minutes keep the rows that a cell
 * cannot decide at a cutoff to a few thousand on the busiest pull requests.
 */
export const slotMs = 10 * 60_000;

/**
 * SQL of the cells of the rows of `events` (as `forms`), after CTEs `ctes`, ordered by pull
 * request and slot: per pull request, event slot and visibility slot `atSlot`, a row of
 * `repo, number, slot, atSlot`, the net change of each count from the forms that become visible
 * (+1) or stop (-1) in `atSlot`, the newest receipt of each source that becomes visible then, the
 * first and last of those times, and the first and last event time.
 */
export function cellRowsSql(events = "pulls_event e", ctes = "") {
  return `WITH ${ctes ? `${ctes}, ` : ""}steps AS (
      SELECT f.*, f.start AS at, 1 AS step FROM (${forms(events)}) f
      UNION ALL
      SELECT f.*, f.stop, -1 FROM (${forms(events)}) f WHERE f.stop IS NOT NULL
    )
    SELECT f.repo, f.number, f.timeline / ${slotMs} AS slot, f.at / ${slotMs} AS at_slot,
      ${metrics.map(([, filter]) => `coalesce(sum(f.step) FILTER (WHERE ${filter}), 0)`).join(", ")},
      ${receiptSources.map(([, filter]) => `max(f.receipt) FILTER (WHERE f.step > 0 AND (${filter}))`).join(", ")},
      min(f.at), max(f.at), min(f.timeline), max(f.timeline)
    FROM steps f GROUP BY f.repo, f.number, slot, at_slot ORDER BY f.repo, f.number, slot, at_slot`;
}

const wholeWidth = 2 + metrics.length;
const timeWidth = receiptSources.length + 4;
const cellBytes = wholeWidth * 4 + timeWidth * 8;

/**
 * One pull request's cells, the numbers of each `cellRowsSql` row after `repo, number`, packed for
 * `pulls_pull.cells`; a receipt that is null is NaN.
 */
export function packCells(rows: readonly (readonly (number | null)[])[]) {
  const buffer = new ArrayBuffer(rows.length * cellBytes);
  const wholes = new Int32Array(buffer);
  const times = new Float64Array(buffer);
  rows.forEach((row, index) => {
    for (let column = 0; column < wholeWidth; column++)
      wholes[(index * cellBytes) / 4 + column] = row[column] ?? 0;
    for (let column = 0; column < timeWidth; column++)
      times[(index * cellBytes + wholeWidth * 4) / 8 + column] =
        row[wholeWidth + column] ?? Number.NaN;
  });
  return new Uint8Array(buffer);
}

/**
 * The window [from, to) and cutoff of a read: it touches slots `loSlot` to `hiSlot`; those from
 * `wholeFrom` up to `wholeTo` lie inside it whole. `cutStart` starts the cutoff's slot.
 */
export type Window = {
  from: number;
  to: number;
  observed: number;
  loSlot: number;
  hiSlot: number;
  wholeFrom: number;
  wholeTo: number;
  cutSlot: number;
  cutStart: number;
};

export function windowAt(from: number, to: number, observed: number): Window {
  const cutSlot = Math.floor(observed / slotMs);
  return {
    from,
    to,
    observed,
    loSlot: Math.floor(from / slotMs),
    hiSlot: Math.floor((to - 1) / slotMs),
    wholeFrom: Math.ceil(from / slotMs),
    wholeTo: Math.floor(to / slotMs),
    cutSlot,
    cutStart: cutSlot * slotMs,
  };
}

/**
 * A range of event time `[from, to)` of one pull request that must be read row by row. `moved` says
 * whether a record of it came after the cutoff: only then can an unknown form be visible there.
 */
export type Range = { repo: string; number: number; from: number; to: number; moved: boolean };

/** What a pull request's cells decide at a cutoff, and the ranges they leave to exact reads. */
export type CellsAt = {
  counts: Counts;
  receipts: Receipts;
  countRanges: Range[];
  receiptRanges: Range[];
};

/**
 * A pull request's counts in the window and newest receipts at the cutoff, from its cells. A cell
 * whose forms all became visible or stopped at or before the cutoff counts whole; one whose forms
 * all did so after it does not count. In a slot that the window cuts, a cell whose event times all
 * fall inside the window counts and one whose event times all fall outside it does not. The rows of
 * a slot with a cell across the window's edge or the cutoff are read one by one instead:
 * `countRanges` and `receiptRanges` name them. A
 * pull request that is not `moved` had every form visible or stopped by the cutoff, so only its
 * cells in the window count, and its receipts are its prepared ones.
 */
export function cellsAt(
  repo: string,
  number: number,
  bytes: Uint8Array | null,
  moved: boolean,
  window: Window
): CellsAt {
  const cells = bytes === null ? 0 : bytes.byteLength / cellBytes;
  const buffer =
    bytes === null || cells === 0
      ? new ArrayBuffer(0)
      : bytes.byteOffset % 8 === 0 && bytes.byteLength === bytes.buffer.byteLength
        ? bytes.buffer
        : bytes.slice().buffer;
  const wholes = new Int32Array(buffer);
  const times = new Float64Array(buffer);
  const wholeStep = cellBytes / 4;
  const timeStep = cellBytes / 8;
  const timeStart = (wholeWidth * 4) / 8;
  const firstAt = timeStart + receiptSources.length;
  const { loSlot, hiSlot, wholeFrom, wholeTo, observed } = window;
  let begin = 0;
  let end = cells;
  if (!moved) {
    let high = cells;
    while (begin < high) {
      const middle = (begin + high) >> 1;
      if ((wholes[middle * wholeStep] as number) < loSlot) begin = middle + 1;
      else high = middle;
    }
    while (end > begin && (wholes[(end - 1) * wholeStep] as number) > hiSlot) end--;
    if (begin === end)
      return { counts: noCounts, receipts: noReceipts, countRanges: [], receiptRanges: [] };
  }
  const exact: number[] = [];
  const receiptRanges: Range[] = [];
  const { from, to } = window;
  const edge = (slot: number) =>
    slot >= loSlot && slot <= hiSlot && (slot < wholeFrom || slot >= wholeTo);
  for (let cell = begin; cell < end; cell++) {
    const slot = wholes[cell * wholeStep] as number;
    const at = cell * timeStep + firstAt;
    const first = times[at] as number;
    const last = times[at + 1] as number;
    if (first <= observed && last > observed) {
      if (!exact.includes(slot)) {
        receiptRanges.push({
          repo,
          number,
          from: slot * slotMs,
          to: (slot + 1) * slotMs,
          moved,
        });
        exact.push(slot);
      }
    } else if (edge(slot) && !exact.includes(slot)) {
      const earliest = times[at + 2] as number;
      const latest = times[at + 3] as number;
      const inside = earliest >= from && latest < to;
      const outside = latest < from || earliest >= to;
      if (!inside && !outside) exact.push(slot);
    }
  }
  sums.fill(0);
  newest.fill(Number.NaN);
  for (let cell = begin; cell < end; cell++) {
    const at = cell * timeStep + timeStart;
    if ((times[at + receiptSources.length + 1] as number) > observed) continue;
    if (moved)
      for (let index = 0; index < receiptSources.length; index++) {
        const seen = times[at + index] as number;
        if (!Number.isNaN(seen) && !(seen <= (newest[index] as number))) newest[index] = seen;
      }
    const base = cell * wholeStep;
    const slot = wholes[base] as number;
    if (slot < loSlot || slot > hiSlot || exact.includes(slot)) continue;
    if (edge(slot) && (times[at + receiptSources.length + 2] as number) < from) continue;
    if (edge(slot) && (times[at + receiptSources.length + 2] as number) >= to) continue;
    for (let index = 0; index < metrics.length; index++)
      sums[index] = (sums[index] as number) + (wholes[base + 2 + index] as number);
  }
  const countRanges: Range[] = [];
  for (const slot of exact)
    if (slot >= loSlot && slot <= hiSlot)
      countRanges.push({
        repo,
        number,
        from: Math.max(window.from, slot * slotMs),
        to: Math.min(window.to, (slot + 1) * slotMs),
        moved,
      });
  const counts = {} as Counts;
  metrics.forEach(([name], index) => {
    counts[name] = sums[index] as number;
  });
  const receipts = {} as Receipts;
  receiptSources.forEach(([name], index) => {
    const seen = newest[index] as number;
    receipts[name] = Number.isNaN(seen) ? null : seen;
  });
  return { counts, receipts, countRanges, receiptRanges };
}

const sums = new Float64Array(metrics.length);
const newest = new Float64Array(receiptSources.length);
const noCounts = Object.freeze(Object.fromEntries(metrics.map(([name]) => [name, 0]))) as Counts;
const noReceipts = Object.freeze(
  Object.fromEntries(receiptSources.map(([name]) => [name, null]))
) as Receipts;

const inRanges = (time: string, undated: 0 | 1) => `json_each($ranges) r CROSS JOIN pulls_event e
  ON e.repo = r.value ->> 'repo' AND e.number = r.value ->> 'number' AND e.undated = ${undated}
    AND ${time} >= r.value ->> 'from' AND ${time} < r.value ->> 'to'`;

function formsIn(where: (f: Form) => string) {
  return Object.values(formsOf("e"))
    .flatMap((f) =>
      f.undated.map(
        (
          undated
        ) => `SELECT r.value ->> 'repo' AS repo, r.value ->> 'number' AS number, e.kind, e.id,
          ${f.known} AS known, ${f.keyed ? "e.undated" : "0"} AS undated,
          ${f.outcome} AS outcome, ${f.receipt} AS receipt
        FROM ${inRanges(f.time, undated)}
        WHERE ${f.keyed ? "" : "r.value ->> 'moved' AND "}${where(f)}`
      )
    )
    .join(" UNION ALL ");
}

/** Per pull request, the count of each metric among the forms visible at the cutoff in the ranges. */
export const rangeCountsSql = `SELECT f.repo, f.number,
    ${metrics.map(([name, filter]) => `count(*) FILTER (WHERE ${filter}) AS ${name}`).join(", ")}
  FROM (${formsIn(visibleAt)}) f
  GROUP BY f.repo, f.number`;

/** Per pull request, the newest receipt of each source among the forms that became visible in the cutoff's slot. */
export const rangeReceiptsSql = `SELECT f.repo, f.number,
    ${receiptSources.map(([name, filter]) => `max(f.receipt) FILTER (WHERE ${filter}) AS ${name}`).join(", ")}
  FROM (${formsIn((f) => `(${f.has} AND ${f.start} >= $cutStart AND ${f.start} <= $observed)`)}) f
  GROUP BY f.repo, f.number`;

/** `aggregate FILTER (WHERE filter AND condition) AS name` for each column. */
export function aggregates(
  columns: readonly (readonly [string, string])[],
  aggregate: string,
  condition = "1"
) {
  return columns
    .map(([name, filter]) => `${aggregate} FILTER (WHERE (${filter}) AND ${condition}) AS ${name}`)
    .join(", ");
}
