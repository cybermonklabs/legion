// The readings a declared chart draws (dispatch://INFRA-2918/artifact/plan-md, D10, "How each kind
// reads the readings write"): each reading row of an eval's items views as one plain record, with
// the reading fields every kind reads named as the platform's chart rules name them, so a kind's
// model reads `rowGroup` and `bound` rather than the readings write's `attributes`. Pure.
import type { EvalItemRow, EvalLink } from "../../../api/types";
import { compareTimestamps, isTimestamp } from "../../../lib/timestamps";
import { type DeclaredInput, type DeclaredSpec, specNumber, specObject, specText } from "./kind";

/** A reading's bound: its value is at least (`>=`) or at most (`<=`) the true value's. */
export type Bound = ">=" | "<=";

/** Why the bounded read of a step series kept a reading (dispatch://INFRA-2918/artifact/plan-md,
 *  D21): the first or the last of its span, its smallest or largest value, its first reading with
 *  no value, or a band's smallest `ci_low` or largest `ci_high`. */
export type KeptRole = NonNullable<EvalItemRow["kept"]>[number];

/** One reading as a declared chart reads it. */
export interface DeclaredReading {
  readonly id: string;
  readonly series: string;
  /** The reading's `row_key`, "" for a reading over time alone. */
  readonly row: string;
  readonly rowKind: string;
  readonly col: string;
  /** `attributes.row_group`, "" where it names none. */
  readonly rowGroup: string;
  /** Null: not measured, for the reason `absentReason` gives. */
  readonly value: number | null;
  readonly absentReason: string;
  readonly unit: string;
  readonly n: number | null;
  readonly nUnit: string;
  readonly ciLow: number | null;
  readonly ciHigh: number | null;
  readonly ciLevel: number | null;
  /** `attributes.bound`, null where the value is the true value. */
  readonly bound: Bound | null;
  readonly note: string;
  readonly source: string;
  /** The reading's own links (D10's `source` and `links` row), which a kind draws where it draws
   *  the reading's row. */
  readonly links: readonly EvalLink[];
  /** When it was measured, as the items read answers it. */
  readonly measuredAt: string;
  /** The same instant in epoch milliseconds, the place a time axis draws it at. */
  readonly measuredMs: number;
  readonly recordedAt: string;
  /** Which range of the header the reading is of. */
  readonly range: "window" | "compare";
  /** True on the newest reading of its group before its range's start, which a step line starts
   *  that range at (plan D20 (a)); a mock-up's readings, which no read answers, leave it out. */
  readonly beforeWindow?: boolean;
  /** The roles the bounded read of a step series kept it for (plan D21), empty where its read
   *  kept every reading; a mock-up's readings leave it out. */
  readonly kept?: readonly KeptRole[];
  /** The id of the reading it corrects, "" for none. */
  readonly replaces: string;
  readonly attributes: Readonly<Record<string, unknown>>;
}

/** The earlier of two readings: by measured time, then by recorded time, then by id. Two times a
 *  whole millisecond apart are ordered by their parsed instants (`Date.parse` is monotone, so the
 *  sign is `compareTimestamps`'), without parsing them again. */
export function compareReadings(a: DeclaredReading, b: DeclaredReading): number {
  if (
    Number.isFinite(a.measuredMs) &&
    Number.isFinite(b.measuredMs) &&
    a.measuredMs !== b.measuredMs
  ) {
    return a.measuredMs < b.measuredMs ? -1 : 1;
  }
  return (
    compareTimestamps(a.measuredAt, b.measuredAt) ||
    (a.recordedAt !== "" && b.recordedAt !== ""
      ? compareTimestamps(a.recordedAt, b.recordedAt)
      : 0) ||
    (a.id < b.id ? -1 : a.id > b.id ? 1 : 0)
  );
}

/**
 * The readings among an items view's rows, oldest first. A reading is the one row kind whose
 * columns carry its id (`readingItemRow`, api/evals_items.go); the day rows and the rows Dispatch
 * computes behind a number carry none, so they are left out. A reading that another names in
 * `replaces` draws nowhere: the correction draws in its place (the readings write's `replaces`,
 * the platform's `supersedes`). The items read leaves a superseded reading out already; this holds
 * where two pages of one series answer the reading and its correction apart. A reading is held
 * once in each range, and once more where it is a range's reading before the window: every page
 * of a step series answers that reading again, and it may be the compare range's own reading too.
 */
export function readingsOf(rows: readonly EvalItemRow[]): DeclaredReading[] {
  const readings = rows.flatMap((row): DeclaredReading[] => {
    const cols = row.cols ?? {};
    const id = cols.id;
    // A time the server did not write could not be ordered (`compareTimestamps`).
    if (typeof id !== "string" || !isTimestamp(row.measured_at)) return [];
    const recordedAt = specText(cols.recorded_at) ?? "";
    const attributes: Readonly<Record<string, unknown>> =
      typeof cols.attributes === "object" && cols.attributes !== null
        ? (cols.attributes as Record<string, unknown>)
        : {};
    const bound = attributes.bound;
    return [
      {
        absentReason: specText(cols.value_absent_reason) ?? "",
        attributes,
        beforeWindow: row.before_window === true,
        bound: bound === ">=" || bound === "<=" ? bound : null,
        ciHigh: specNumber(cols.ci_high),
        ciLevel: specNumber(cols.ci_level),
        ciLow: specNumber(cols.ci_low),
        col: specText(cols.col) ?? "",
        id,
        kept: row.kept ?? [],
        links: row.links ?? [],
        measuredAt: row.measured_at,
        measuredMs: Date.parse(row.measured_at),
        n: specNumber(cols.n),
        nUnit: specText(cols.n_unit) ?? "",
        note: specText(cols.note) ?? "",
        range: row.range,
        recordedAt: isTimestamp(recordedAt) ? recordedAt : "",
        replaces: specText(cols.replaces) ?? "",
        row: row.row_key,
        rowGroup: specText(attributes.row_group) ?? "",
        rowKind: row.row_kind,
        series: specText(cols.series) ?? "",
        source: row.source,
        unit: specText(cols.unit) ?? "",
        value: specNumber(cols.value),
      },
    ];
  });
  const replaced = new Set(readings.map((reading) => reading.replaces).filter((id) => id !== ""));
  const seen = new Set<string>();
  return readings
    .filter((reading) => {
      const place = `${reading.id}\n${reading.range}\n${reading.beforeWindow === true}`;
      if (replaced.has(reading.id) || seen.has(place)) return false;
      seen.add(place);
      return true;
    })
    .sort(compareReadings);
}

/** The newest reading of each cell of `readings`, keyed by `cellOf`, in the order of their cells'
 *  first readings. */
export function newestByCell(
  readings: readonly DeclaredReading[],
  cellOf: (reading: DeclaredReading) => string
): Map<string, DeclaredReading> {
  const newest = new Map<string, DeclaredReading>();
  for (const reading of readings) {
    const cell = cellOf(reading);
    const held = newest.get(cell);
    if (held === undefined || compareReadings(held, reading) <= 0) newest.set(cell, reading);
  }
  return newest;
}

/** A mock-up's point as a reading of a chart's y series, so the chart draws it as it draws one:
 *  the point's interval, at the mock-up's `ciLevel`, and its count, with the place and the value
 *  `placed` gives it. A read answers none of the rest: a mock-up's readings are the window's. */
export function mockupReading(
  point: DeclaredSpec,
  ciLevel: number | null,
  placed: Pick<
    DeclaredReading,
    "col" | "id" | "measuredMs" | "note" | "row" | "rowGroup" | "series" | "value"
  >
): DeclaredReading {
  const ciHigh = specNumber(point.ci_high);
  return {
    ...placed,
    absentReason: "",
    attributes: {},
    bound: null,
    ciHigh,
    ciLevel: ciHigh === null ? null : ciLevel,
    ciLow: specNumber(point.ci_low),
    links: [],
    // A time `compareTimestamps` reads, the instant `measuredMs` names, as any reading's is.
    measuredAt: new Date(placed.measuredMs).toISOString(),
    n: specNumber(point.n),
    nUnit: "",
    range: "window",
    recordedAt: "",
    replaces: "",
    rowKind: "mockup",
    source: "",
    unit: "",
  };
}

/** The mock-up a chart's spec gives (`mockup`), and whether it stands for the chart's readings of
 *  its y series (`mocked`): it does where none of them holds a value. */
export type MockupStanding =
  | { readonly mocked: true; readonly mockup: DeclaredSpec }
  | { readonly mocked: false; readonly mockup: DeclaredSpec | null };

/** Whether the mock-up `spec` gives stands for `measured`, the chart's readings of its y series. */
export function mockupOf(spec: DeclaredSpec, measured: readonly DeclaredReading[]): MockupStanding {
  const mockup = spec.mockup === undefined ? null : specObject(spec.mockup);
  return mockup !== null && !measured.some((reading) => reading.value !== null)
    ? { mocked: true, mockup }
    : { mocked: false, mockup };
}

/** The readings a chart of one y series (`ySeries`) may draw (`drawable`): the window's, and the
 *  compare range's while one is set (`comparing`), whatever the views still hold; and its y
 *  series' among them (`readings`), or where none of those holds a value and the spec gives a
 *  mock-up, the mock-up's points as readings (`mock`). */
export function yReadingsOf(
  spec: DeclaredSpec,
  input: DeclaredInput,
  ySeries: string,
  mock: (mockup: DeclaredSpec, series: string) => DeclaredReading[]
): MockupStanding & {
  readonly comparing: boolean;
  readonly drawable: DeclaredReading[];
  readonly readings: DeclaredReading[];
} {
  const comparing = input.compare !== null;
  const drawable = input.readings.filter((reading) => comparing || reading.range === "window");
  const measured = drawable.filter((reading) => reading.series === ySeries);
  const standing = mockupOf(spec, measured);
  const readings = standing.mocked ? mock(standing.mockup, ySeries) : measured;
  return { ...standing, comparing, drawable, readings };
}
