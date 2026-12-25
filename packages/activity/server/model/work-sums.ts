import type { Database } from "bun:sqlite";
import type { ClassifiedInterval } from "../sources/types";

export type Bindings = Record<string, number | string | null>;
export type Work = { rowKey: string; state: string; classifier: string | null; ms: number };
type Span = { from: number; to: number };
type Part = { state: string; tag: string; starts: number[]; ends: number[] };
type HourRow = {
  rowKey: string;
  state: string;
  tag: string;
  ms: number;
  hour: number | null;
  slope: number | null;
  edges: Uint8Array | null;
  lo: number | null;
  hi: number | null;
};

export const workHourMs = 3_600_000;

// One row holds a session's elapsed time in one state and hour. `slope` counts the
// intervals open at the start of the hour; `edges` packs each later change in that
// hour as LEB128 varints: milliseconds since the previous change, then the new count.
export const workSumsMigrationSql = `
  CREATE TABLE work_hours (
    host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL,
    state TEXT NOT NULL, classifier_tag TEXT NOT NULL,
    ms INTEGER NOT NULL CHECK (ms > 0), slope INTEGER NOT NULL CHECK (slope >= 0), edges BLOB,
    PRIMARY KEY (host, session_id, hour, state, classifier_tag)
  ) WITHOUT ROWID, STRICT;
  CREATE INDEX work_hours_hour ON work_hours (hour);
`;

export const stageWorkSumsSql = `
  CREATE TEMP TABLE stage_work_hours (
    host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL,
    state TEXT NOT NULL, classifier_tag TEXT NOT NULL,
    ms INTEGER NOT NULL, slope INTEGER NOT NULL, edges BLOB,
    PRIMARY KEY (host, session_id, hour, state, classifier_tag)
  ) WITHOUT ROWID, STRICT;
`;

export type OutsideInterval = Span & { state: "outside_classifier" | "residual_gap" };

// Gaps inside the transcript span, clipped to the window. A gap between the classifier's first
// start and last end, which can lie outside the window, is residual; other gaps are outside it.
export function outsideIntervals(
  span: Span,
  intervals: readonly Span[],
  classified: Span | undefined,
  from: number,
  to: number
): OutsideInterval[] {
  if (span.from >= to || span.to <= from) return [];
  const lo = Math.max(span.from, from);
  const hi = Math.min(span.to, to);
  const ranges: [number, number][] = [
    [lo, lo],
    [hi, hi],
  ];
  let first = classified?.from ?? Number.POSITIVE_INFINITY;
  let last = classified?.to ?? Number.NEGATIVE_INFINITY;
  for (const interval of intervals) {
    if (interval.from >= hi || interval.to <= lo) continue;
    const start = Math.max(lo, interval.from);
    const end = Math.min(hi, interval.to);
    ranges.push([start, end]);
    first = Math.min(first, start);
    last = Math.max(last, end);
  }
  ranges.sort((a, b) => a[0] - b[0] || a[1] - b[1]);
  const gaps: OutsideInterval[] = [];
  let previous: number | null = null;
  for (const [start, end] of ranges) {
    if (previous !== null && previous < start) {
      gaps.push({
        from: previous,
        to: start,
        state: previous > first && start < last ? "residual_gap" : "outside_classifier",
      });
    }
    previous = previous === null ? end : Math.max(previous, end);
  }
  return gaps;
}

function writeVarint(out: number[], value: number) {
  let rest = value;
  while (rest >= 0x80) {
    out.push((rest % 0x80) | 0x80);
    rest = Math.floor(rest / 0x80);
  }
  out.push(rest);
}

// Elapsed milliseconds from the start of the hour to `offset`, from one stored row.
export function workWithin(slope: number, edges: Uint8Array | null, offset: number): number {
  let elapsed = 0;
  let at = 0;
  let active = slope;
  let i = 0;
  while (edges !== null && i < edges.length) {
    let delta = 0;
    let scale = 1;
    let byte: number;
    do {
      byte = edges[i++] ?? 0;
      delta += (byte & 0x7f) * scale;
      scale *= 0x80;
    } while (byte & 0x80);
    const next = at + delta;
    if (next >= offset) break;
    elapsed += active * (next - at);
    at = next;
    active = 0;
    scale = 1;
    do {
      byte = edges[i++] ?? 0;
      active += (byte & 0x7f) * scale;
      scale *= 0x80;
    } while (byte & 0x80);
  }
  return elapsed + active * (offset - at);
}

export type WorkHour = { hour: number; ms: number; slope: number; edges: Uint8Array | null };

// Overlapping intervals in one state add. Starts before `cut` count from `cut`.
export function workHours(starts: readonly number[], ends: readonly number[], cut: number) {
  const opened: number[] = [];
  const closed: number[] = [];
  for (let i = 0; i < starts.length; i++) {
    const end = ends[i] as number;
    if (end <= cut) continue;
    opened.push(Math.max(starts[i] as number, cut));
    closed.push(end);
  }
  const up = Float64Array.from(opened).sort();
  const down = Float64Array.from(closed).sort();
  const ats: number[] = [];
  const deltas: number[] = [];
  let i = 0;
  let j = 0;
  while (i < up.length || j < down.length) {
    const at = Math.min(up[i] ?? Number.POSITIVE_INFINITY, down[j] ?? Number.POSITIVE_INFINITY);
    let delta = 0;
    while (up[i] === at) {
      delta++;
      i++;
    }
    while (down[j] === at) {
      delta--;
      j++;
    }
    if (delta !== 0) {
      ats.push(at);
      deltas.push(delta);
    }
  }
  const rows: WorkHour[] = [];
  let active = 0;
  let hour = 0;
  let k = 0;
  while (k < ats.length) {
    if (active === 0) hour = Math.floor((ats[k] as number) / workHourMs) * workHourMs;
    while (k < ats.length && (ats[k] as number) <= hour) active += deltas[k++] as number;
    const slope = active;
    const end = hour + workHourMs;
    const packed: number[] = [];
    let previous = hour;
    let ms = 0;
    while (k < ats.length && (ats[k] as number) < end) {
      const at = ats[k] as number;
      ms += active * (at - previous);
      writeVarint(packed, at - previous);
      previous = at;
      active += deltas[k++] as number;
      writeVarint(packed, active);
    }
    ms += active * (end - previous);
    if (ms > 0)
      rows.push({ hour, ms, slope, edges: packed.length ? Uint8Array.from(packed) : null });
    hour = end;
  }
  return rows;
}

export function createWorkStager(db: Database, from: number, to: number) {
  const insert = db.query("INSERT INTO stage_work_hours VALUES (?, ?, ?, ?, ?, ?, ?, ?)");
  return function stage(
    host: string,
    sessionId: string,
    intervals: readonly ClassifiedInterval[],
    classified: Span | undefined,
    span: Span | undefined
  ) {
    const parts = new Map<string, Part>();
    const add = (state: string, tag: string, start: number, end: number) => {
      const key = `${state}\u0000${tag}`;
      let part = parts.get(key);
      if (part === undefined) {
        part = { state, tag, starts: [], ends: [] };
        parts.set(key, part);
      }
      part.starts.push(start);
      part.ends.push(end);
    };
    for (const { from: start, to: end, state, classifier } of intervals)
      add(state, classifier, start, end);
    if (span !== undefined)
      for (const gap of outsideIntervals(span, intervals, classified, from, to))
        add(gap.state, "", gap.from, gap.to);
    for (const { state, tag, starts, ends } of parts.values())
      for (const row of workHours(starts, ends, from))
        insert.run(host, sessionId, row.hour, state, tag, row.ms, row.slope, row.edges);
  };
}

function workBoundary(row: WorkHour, elapsed: number) {
  let from = 0;
  let to = workHourMs;
  while (from < to) {
    const middle = Math.floor((from + to) / 2);
    if (workWithin(row.slope, row.edges, middle) < elapsed) from = middle + 1;
    else to = middle;
  }
  return row.hour + from;
}

/** Reads the extent contributed by classified intervals when their saved sums are kept. */
export function createSavedWorkExtent(db: Database) {
  const edges = db.query<WorkHour, [string, string]>(
    `SELECT hour, ms, slope, edges FROM work_hours
    WHERE host = ?1 AND session_id = ?2 AND classifier_tag <> '' AND hour IN (
      SELECT min(hour) FROM work_hours WHERE host = ?1 AND session_id = ?2 AND classifier_tag <> ''
      UNION
      SELECT max(hour) FROM work_hours WHERE host = ?1 AND session_id = ?2 AND classifier_tag <> ''
    )`
  );
  return (host: string, sessionId: string): Span | undefined => {
    let from = Number.POSITIVE_INFINITY;
    let to = Number.NEGATIVE_INFINITY;
    for (const row of edges.all(host, sessionId)) {
      from = Math.min(from, workBoundary(row, 1) - 1);
      to = Math.max(to, workBoundary(row, row.ms));
    }
    return from < to ? { from, to } : undefined;
  };
}

export function publishWorkSums(db: Database, full: boolean, from: number) {
  if (full && db.query("SELECT 1 FROM stage_retained_work LIMIT 1").get() === null) {
    db.run("DELETE FROM work_hours");
  } else if (full) {
    db.run(
      "DELETE FROM work_hours WHERE (host, session_id) NOT IN (SELECT host, session_id FROM stage_retained_work)"
    );
  } else {
    db.run(
      `DELETE FROM work_hours WHERE (host, session_id) IN (
        SELECT host, session_id FROM changed_sessions UNION SELECT host, session_id FROM stage_changed_work
      ) AND (host, session_id) NOT IN (SELECT host, session_id FROM stage_retained_work)`
    );
  }
  db.run("DELETE FROM work_hours WHERE hour <= ?", [from - workHourMs]);
  db.run("INSERT INTO work_hours SELECT * FROM stage_work_hours");
  db.run("DELETE FROM classifier_coverage");
  db.run(`INSERT INTO classifier_coverage
    SELECT host, group_concat(classifier_tag, ', ' ORDER BY classifier_tag)
    FROM (SELECT DISTINCT host, classifier_tag FROM work_hours WHERE classifier_tag <> '') GROUP BY host`);
}

export const verifiedWorkCoverage = `verified_work_coverage AS (
  SELECT c.host, c.session_id, c.complete_through, EXISTS (
    SELECT 1 FROM uncounted_work u
    WHERE (u.host, u.session_id) = (c.host, c.session_id) AND u.cause = 'recovery_unavailable'
      AND EXISTS (SELECT 1 FROM generation WHERE uncounted_work_generation_id IS id)
  ) AS recovery_unavailable
  FROM session_work_coverage c
  WHERE EXISTS (SELECT 1 FROM generation WHERE work_sums_generation_id = id)
)`;

export const transcriptCoverage = `transcript_coverage AS (
  SELECT host, max(complete_through) AS transcript_through
  FROM coverage WHERE source = 'transcripts' GROUP BY host
)`;

/**
 * A session whose last record is this close to its certified time may still be running. Replayed
 * on 16 earlier import cuts of the INFRA sessions, with the hour of lag the preview has: of the
 * sessions with a record in the hour after the cut, a 15-minute margin caught 73 %, and this one
 * 89 %; 0.49 % of the sessions it called complete had such a record.
 */
export const openSessionMs = 60 * 60_000;

/**
 * A session's work inside the window may be missing, so it is incomplete, when it has no certified
 * time, or when the window reaches past its certified time and its last record is later than, or
 * within `openSessionMs` of, that time: its certification stops before its own last record, or it
 * may have run on after the import's newest record. The import's lag alone marks no session: the
 * page states it once as the time activity is measured through. `w` is the session's verified work
 * coverage and `s` its span; a session with no span counts as running to the window's end.
 */
export const workIncomplete = `w.complete_through IS NULL OR w.recovery_unavailable = 1
  OR ($to > w.complete_through AND coalesce(s.to_at, $to) > w.complete_through - ${openSessionMs})`;

// A population row may carry the period in which its session belongs to the row (`from_at`,
// `to_at`; NULL is unbounded). Overlapping periods of one session in one row merge, so a session counts
// once per row. Whole hours inside a period are summed in SQLite; only the hour at each period
// edge is decoded, so no bound is rounded. CROSS JOIN keeps the selected sessions as the outer
// loop: SQLite otherwise scans work_hours_hour from the window start across every session.
export const workHourRows = `, ${verifiedWorkCoverage},
  work_spans AS (
    SELECT p.rowKey, p.host, p.session_id, max($from, coalesce(p.from_at, $from)) AS lo,
      min($to, c.complete_through, coalesce(p.to_at, $to)) AS hi
    FROM population p JOIN verified_work_coverage c USING (host, session_id)
  ), work_reach AS (
    SELECT *, max(hi) OVER (
      PARTITION BY rowKey, host, session_id ORDER BY lo, hi ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING
    ) AS reach
    FROM work_spans WHERE hi > lo
  ), work_islands AS (
    SELECT *, sum(reach IS NULL OR reach < lo) OVER (
      PARTITION BY rowKey, host, session_id ORDER BY lo, hi ROWS UNBOUNDED PRECEDING
    ) AS island
    FROM work_reach
  ), work_measured AS MATERIALIZED (
    SELECT rowKey, host, session_id, min(lo) AS lo, max(hi) AS hi
    FROM work_islands GROUP BY rowKey, host, session_id, island
  )
  SELECT p.rowKey, w.state, w.classifier_tag AS tag, sum(w.ms) AS ms,
    NULL AS hour, NULL AS slope, NULL AS edges, NULL AS lo, NULL AS hi
  FROM work_measured p CROSS JOIN work_hours w ON w.host = p.host AND w.session_id = p.session_id
    AND w.hour >= (p.lo + ${workHourMs - 1}) / ${workHourMs} * ${workHourMs}
    AND w.hour <= p.hi - ${workHourMs}
  GROUP BY p.rowKey, w.state, w.classifier_tag
  UNION ALL
  SELECT p.rowKey, w.state, w.classifier_tag, w.ms, w.hour, w.slope, w.edges,
    max(p.lo, w.hour), min(p.hi, w.hour + ${workHourMs})
  FROM work_measured p CROSS JOIN work_hours w ON w.host = p.host AND w.session_id = p.session_id
    AND w.hour > p.lo - ${workHourMs} AND w.hour < p.hi
    AND (w.hour < p.lo OR w.hour > p.hi - ${workHourMs})
`;

export function readWork(db: Database, base: string, bindings: Bindings): Work[] {
  if (typeof bindings.from !== "number" || typeof bindings.to !== "number")
    throw new Error("A work read needs a numeric window.");
  const totals = new Map<string, Work>();
  for (const row of db.query<HourRow, Bindings>(base + workHourRows).all(bindings)) {
    let ms = row.ms;
    if (row.hour !== null) {
      const slope = row.slope ?? 0;
      ms =
        workWithin(slope, row.edges, (row.hi ?? row.hour) - row.hour) -
        workWithin(slope, row.edges, (row.lo ?? row.hour) - row.hour);
    }
    const key = `${row.rowKey}\u0000${row.state}\u0000${row.tag}`;
    const total = totals.get(key);
    if (total) total.ms += ms;
    else
      totals.set(key, {
        rowKey: row.rowKey,
        state: row.state,
        classifier: row.tag === "" ? null : row.tag,
        ms,
      });
  }
  const compare = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);
  return [...totals.values()]
    .filter(({ ms }) => ms > 0)
    .sort(
      (a, b) =>
        Number(a.classifier === null) - Number(b.classifier === null) ||
        compare(a.rowKey, b.rowKey) ||
        compare(a.state, b.state) ||
        compare(a.classifier ?? "", b.classifier ?? "")
    );
}
