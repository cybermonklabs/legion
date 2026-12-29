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
  hour: number;
  slope: number;
  edges: Uint8Array | null;
  lo: number;
  hi: number;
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

const packedWorkColumns = `
  host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL,
  state TEXT NOT NULL, classifier_tag TEXT NOT NULL,
  ms INTEGER NOT NULL, slope INTEGER NOT NULL, edges BLOB,
  PRIMARY KEY (host, session_id, hour, state, classifier_tag)
`;

export const stageWorkSumsSql = `
  CREATE TEMP TABLE stage_work_hours (${packedWorkColumns}) WITHOUT ROWID, STRICT;
  CREATE TEMP TABLE stage_previous_work_hours (${packedWorkColumns}) WITHOUT ROWID, STRICT;
  CREATE TEMP TABLE stage_previous_work_spans (
    host TEXT NOT NULL, session_id TEXT NOT NULL, from_at INTEGER NOT NULL, to_at INTEGER NOT NULL,
    PRIMARY KEY (host, session_id)
  ) WITHOUT ROWID, STRICT;
`;

const workHistoryColumns = `
  host TEXT NOT NULL, session_id TEXT NOT NULL,
  from_at INTEGER NOT NULL, to_at INTEGER NOT NULL,
  measuring_again INTEGER NOT NULL, revision TEXT, observed_revision TEXT,
  PRIMARY KEY (host, session_id)
`;

export const workHistoryMigrationSql = `
  CREATE TABLE session_work_history (generation_id TEXT NOT NULL, ${workHistoryColumns})
    WITHOUT ROWID, STRICT;
`;

export const stageWorkHistorySql = `
  CREATE TEMP TABLE stage_session_work_history (
    disposition TEXT NOT NULL CHECK (disposition IN ('retained', 'certified_reuse', 'recovered')),
    ${workHistoryColumns}
  ) WITHOUT ROWID, STRICT;
`;

export const currentWorkHistory = `current_work_history AS (
  SELECT h.* FROM session_work_history h
  WHERE h.generation_id = (SELECT id FROM generation)
)`;

export const remeasurementOverlaps = `h.measuring_again = 1
  AND max($from, p.from_at, h.from_at) < min($to, p.to_at, h.to_at, w.complete_through)`;

export function stageKeptWork(db: Database, from: number, to: number) {
  db.query<unknown, { from: number; to: number }>(`WITH ${currentWorkHistory}
    INSERT OR IGNORE INTO stage_session_work_history
    SELECT CASE WHEN fresh.host IS NULL THEN 'retained' ELSE 'certified_reuse' END,
      w.host, w.session_id, max($from, coalesce(h.from_at, g.start_at)),
      min($to, coalesce(h.to_at, g.end_at)),
      coalesce(h.measuring_again, 0), CASE WHEN h.host IS NULL THEN r.revision ELSE h.revision END,
      observed.revision
    FROM generation g CROSS JOIN session_work_coverage w
    LEFT JOIN current_work_history h USING (host, session_id)
    LEFT JOIN interval_revisions r USING (host, session_id)
    LEFT JOIN stage_interval_revisions observed USING (host, session_id)
    LEFT JOIN stage_session_work_coverage fresh USING (host, session_id)
    WHERE g.work_sums_generation_id = g.id AND g.session_spans_generation_id = g.id
      AND (fresh.host IS NULL OR (
        (h.host IS NOT NULL OR EXISTS (
          SELECT 1 FROM stage_retained_work kept WHERE (kept.host, kept.session_id) = (w.host, w.session_id)
        )) AND NOT EXISTS (
          SELECT 1 FROM stage_interval_sessions i WHERE (i.host, i.session_id) = (w.host, w.session_id)
        )
      ))
      AND (
        EXISTS (SELECT 1 FROM stage_memberships m WHERE (m.host, m.session_id) = (w.host, w.session_id))
        OR EXISTS (SELECT 1 FROM stage_experiment_memberships e WHERE (e.host, e.session_id) = (w.host, w.session_id))
      )`).run({ from, to });
}

export function stageKeptRows(db: Database, full: boolean) {
  db.run(`DELETE FROM stage_work_hours AS w WHERE NOT EXISTS (
    SELECT 1 FROM stage_session_work_coverage c WHERE (c.host, c.session_id) = (w.host, w.session_id)
  )`);
  db.run(`INSERT INTO stage_session_work_coverage
    SELECT w.* FROM stage_session_work_history h CROSS JOIN session_work_coverage w USING (host, session_id)
    WHERE h.disposition = 'retained'`);
  if (full)
    db.run(`INSERT INTO stage_work_hours
    SELECT w.* FROM stage_session_work_history h CROSS JOIN work_hours w USING (host, session_id)
    WHERE h.disposition <> 'recovered'
      AND h.from_at < h.to_at AND w.hour > h.from_at - ${workHourMs} AND w.hour < h.to_at
      AND NOT EXISTS (
        SELECT 1 FROM stage_previous_work_spans p WHERE (p.host, p.session_id) = (h.host, h.session_id)
      )`);
  db.run(`INSERT INTO stage_work_hours
    SELECT w.* FROM stage_session_work_history h CROSS JOIN stage_previous_work_hours w USING (host, session_id)
    WHERE h.disposition <> 'recovered'`);
  db.run(`INSERT INTO stage_session_spans
    SELECT s.host, s.session_id, max(s.from_at, h.from_at), min(s.to_at, h.to_at)
    FROM stage_session_work_history h CROSS JOIN session_spans s USING (host, session_id)
    WHERE h.disposition <> 'recovered' AND s.to_at > h.from_at AND s.from_at < h.to_at
      AND (${
        full
          ? "1"
          : `EXISTS (
        SELECT host, session_id FROM changed_sessions c WHERE (c.host, c.session_id) = (h.host, h.session_id)
        UNION ALL
        SELECT host, session_id FROM stage_changed_work c WHERE (c.host, c.session_id) = (h.host, h.session_id)
      )`
      })
    ON CONFLICT (host, session_id) DO UPDATE SET
      from_at = min(from_at, excluded.from_at), to_at = max(to_at, excluded.to_at)`);
  db.run(`INSERT INTO stage_session_spans
    SELECT p.* FROM stage_previous_work_spans p JOIN stage_session_work_history h USING (host, session_id)
    WHERE h.disposition <> 'recovered' AND p.to_at > p.from_at
    ON CONFLICT (host, session_id) DO UPDATE SET
      from_at = min(from_at, excluded.from_at), to_at = max(to_at, excluded.to_at)`);
  db.run(`UPDATE stage_session_work_history AS h
    SET from_at = min(h.from_at, p.from_at), to_at = max(h.to_at, p.to_at)
    FROM stage_previous_work_spans p
    WHERE h.disposition <> 'recovered' AND (p.host, p.session_id) = (h.host, h.session_id)`);
}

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

// Elapsed time from the start of one stored hour, in the same units as `offset`.
export function workWithin(
  slope: number,
  edges: Uint8Array | null,
  offset: number,
  unitsPerMs = 1
): number {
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
    const next = at + delta * unitsPerMs;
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

export function createWorkStager(
  db: Database,
  from: number,
  to: number,
  table: "stage_work_hours" | "stage_previous_work_hours" = "stage_work_hours"
) {
  const insert = db.query(`INSERT INTO ${table} VALUES (?, ?, ?, ?, ?, ?, ?, ?)`);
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

export function publishWorkSums(db: Database, full: boolean, from: number, generation: string) {
  if (full) {
    db.run("DELETE FROM work_hours");
  } else {
    db.run(
      `DELETE FROM work_hours WHERE (host, session_id) IN (
        SELECT candidate.host, candidate.session_id FROM (
          SELECT d.host, d.session_id FROM (
            SELECT host, session_id FROM changed_sessions
            UNION SELECT host, session_id FROM stage_changed_work
          ) d LEFT JOIN stage_session_work_history h USING (host, session_id)
          WHERE h.host IS NULL OR h.disposition = 'recovered'
          UNION
          SELECT p.host, p.session_id FROM stage_previous_work_spans p
          JOIN stage_session_work_history h USING (host, session_id) WHERE h.disposition <> 'recovered'
        ) candidate
        WHERE EXISTS (
          SELECT 1 FROM stage_work_hours w WHERE (w.host, w.session_id) = (candidate.host, candidate.session_id)
        ) OR NOT EXISTS (
          SELECT 1 FROM stage_session_work_coverage c WHERE (c.host, c.session_id) = (candidate.host, candidate.session_id)
        ) OR (
          NOT EXISTS (
            SELECT 1 FROM stage_memberships m WHERE (m.host, m.session_id) = (candidate.host, candidate.session_id)
          ) AND NOT EXISTS (
            SELECT 1 FROM stage_experiment_memberships e WHERE (e.host, e.session_id) = (candidate.host, candidate.session_id)
          )
        )
      )`
    );
  }
  db.run("DELETE FROM work_hours WHERE hour <= ?", [from - workHourMs]);
  db.run("INSERT INTO work_hours SELECT * FROM stage_work_hours");
  db.run("DELETE FROM session_work_history");
  db.run(
    `INSERT INTO session_work_history
    SELECT ?, host, session_id, from_at, to_at, measuring_again, revision, observed_revision
    FROM stage_session_work_history`,
    [generation]
  );
  db.run("DELETE FROM classifier_coverage");
  db.run(`INSERT INTO classifier_coverage
    SELECT host, group_concat(classifier_tag, ', ' ORDER BY classifier_tag)
    FROM (SELECT DISTINCT host, classifier_tag FROM work_hours WHERE classifier_tag <> '') GROUP BY host`);
}

const retainedBounds = `FROM session_work_history h
  WHERE (h.host, h.session_id) = (c.host, c.session_id)
    AND h.generation_id = (SELECT id FROM generation)`;

/** Whether the saved work sums describe the current generation. */
export const workSumsCurrentSql =
  "EXISTS (SELECT 1 FROM generation WHERE work_sums_generation_id = id)";

/** The current generation records a failed recovery for this host-qualified session. */
export function workRecoveryUnavailable(alias: string): string {
  return `EXISTS (
    SELECT 1 FROM uncounted_work u
    WHERE (u.host, u.session_id) = (${alias}.host, ${alias}.session_id)
      AND u.cause = 'recovery_unavailable'
      AND EXISTS (SELECT 1 FROM generation WHERE uncounted_work_generation_id IS id)
  )`;
}

/** Scalar lookups keep SQLite from materializing this query on the right of a LEFT JOIN. */
export const verifiedWorkCoverage = `verified_work_coverage AS (
  SELECT c.host, c.session_id, c.complete_through,
    (SELECT h.from_at ${retainedBounds}) AS retained_from,
    (SELECT h.to_at ${retainedBounds}) AS retained_to,
    ${workRecoveryUnavailable("c")} AS recovery_unavailable
  FROM session_work_coverage c
  WHERE ${workSumsCurrentSql}
)`;

export const transcriptCoverage = `transcript_coverage AS (
  SELECT host, max(complete_through) AS transcript_through
  FROM coverage WHERE source = 'transcripts' GROUP BY host
)`;

/**
 * SQL for the confirmed cutoff of a group of hosts. A host whose last record and import
 * are both older than the idle margin does not bound the group. If every host is idle,
 * the cutoff is the window end. A host without a confirmed cutoff makes it unknown.
 */
export function workCutoffSql(spans: string, idleMs: number) {
  return {
    idleHosts: `idle_hosts AS MATERIALIZED (
      SELECT h.host FROM transcript_coverage h
      WHERE CASE WHEN h.transcript_through < $to - ${idleMs}
        THEN (SELECT max(sp.to_at) FROM ${spans} sp WHERE sp.host = h.host) < $to - ${idleMs}
      END
    )`,
    activityThrough: `CASE WHEN count(*) = count(transcript_through)
      THEN coalesce(min(transcript_through) FILTER (WHERE i.host IS NULL), $to)
    END`,
  };
}

/**
 * A session whose last record is this close to its certified time may still be running.
 * The margin accounts for records that can arrive in a later import.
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
  OR ($to > w.complete_through AND coalesce(s.to_at, $to) > w.complete_through - ${openSessionMs})
  OR EXISTS (
    SELECT 1 FROM session_work_history h
    WHERE (h.host, h.session_id) = (w.host, w.session_id)
      AND h.generation_id = (SELECT id FROM generation)
      AND (
        ($from < h.from_at AND coalesce(s.from_at, $from) < h.from_at)
        OR ($to > h.to_at AND coalesce(s.to_at, $to) > h.to_at)
      )
  )`;

// A population row may carry the period in which its session belongs to the row (`from_at`,
// `to_at`; NULL is unbounded). Overlapping periods of one session in one row merge, so a session counts
// once per row. Whole hours inside a period are summed in SQLite; only the hour at each period
// edge is decoded, so no bound is rounded. CROSS JOIN keeps the selected sessions as the outer
// loop: SQLite otherwise scans work_hours_hour from the window start across every session.
export const measuredWorkPeriods = `${verifiedWorkCoverage},
  work_spans AS (
    SELECT p.rowKey, p.host, p.session_id,
      max($from, coalesce(p.from_at, $from), coalesce(c.retained_from, $from)) AS lo,
      min($to, c.complete_through, coalesce(p.to_at, $to), coalesce(c.retained_to, $to)) AS hi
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
  )`;

/** Work periods when each row key and session has one span, as for experiment membership. */
export const measuredSpanPeriods = `work_measured AS MATERIALIZED (
    SELECT * FROM (
      SELECT p.rowKey, p.host, p.session_id,
        max($from, coalesce(p.from_at, $from), coalesce(h.from_at, $from)) AS lo,
        min($to, c.complete_through, coalesce(p.to_at, $to), coalesce(h.to_at, $to)) AS hi
      FROM (SELECT DISTINCT rowKey, host, session_id, from_at, to_at FROM population) p
      JOIN session_work_coverage c USING (host, session_id)
      LEFT JOIN session_work_history h ON h.host = p.host AND h.session_id = p.session_id
        AND h.generation_id = (SELECT id FROM generation)
      WHERE EXISTS (SELECT 1 FROM generation WHERE work_sums_generation_id = id)
    ) WHERE hi > lo
  )`;

const hourRowsOf = (periods: string) => `, ${periods}
  SELECT p.rowKey, w.state, w.classifier_tag AS tag, w.ms, w.hour, w.slope, w.edges, p.lo, p.hi
  FROM work_measured p CROSS JOIN work_hours w ON w.host = p.host AND w.session_id = p.session_id
    AND w.hour > p.lo - ${workHourMs} AND w.hour < p.hi
`;

export const workHourRows = hourRowsOf(measuredWorkPeriods);
const spanHourRows = hourRowsOf(measuredSpanPeriods);

/** How a work read picks its periods and narrows the first and last millisecond of the window. */
type WorkOptions = { oneSpan?: boolean; fromTrimNs?: number; toTrimNs?: number };

/** The window's numeric bounds, the units of a read and its trims. */
function workRead(base: string, bindings: Bindings, options: WorkOptions) {
  const { from, to } = bindings;
  if (typeof from !== "number" || typeof to !== "number")
    throw new Error("A work read needs a numeric window.");
  const { oneSpan = false, fromTrimNs = 0, toTrimNs = 0 } = options;
  // A trim cuts inside a millisecond, so such a read counts in integer nanoseconds instead.
  const unitsPerMs = fromTrimNs > 0 || toTrimNs > 0 ? 1_000_000 : 1;
  const sql = base + (oneSpan ? spanHourRows : workHourRows);
  return { from, to, unitsPerMs, fromTrimNs, toTrimNs, sql };
}

type WorkRead = ReturnType<typeof workRead>;

/**
 * One stored hour row's work inside the window, in `read.unitsPerMs` units: whole milliseconds, or
 * integer nanoseconds when a trim cuts a bound inside a millisecond. It is an integer either way,
 * and 0 when the window and its trims leave the row nothing.
 */
function hourAmount(row: HourRow, read: WorkRead): number {
  const { from, to, unitsPerMs, fromTrimNs, toTrimNs } = read;
  const lo = Math.max(row.lo, row.hour);
  const hi = Math.min(row.hi, row.hour + workHourMs);
  const start = (lo - row.hour) * unitsPerMs + (lo === from ? fromTrimNs : 0);
  const end = (hi - row.hour) * unitsPerMs - (hi === to ? toTrimNs : 0);
  if (end <= start) return 0;
  // The stored total is exact for a whole hour, and needs no walk over the hour's edges.
  if (start === 0 && end === workHourMs * unitsPerMs) return row.ms * unitsPerMs;
  return (
    workWithin(row.slope, row.edges, end, unitsPerMs) -
    workWithin(row.slope, row.edges, start, unitsPerMs)
  );
}

const compareText = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);
const workOrder = (
  a: { rowKey: string; state: string; classifier: string | null },
  b: { rowKey: string; state: string; classifier: string | null }
) =>
  Number(a.classifier === null) - Number(b.classifier === null) ||
  compareText(a.rowKey, b.rowKey) ||
  compareText(a.state, b.state) ||
  compareText(a.classifier ?? "", b.classifier ?? "");

/**
 * The work of each row key in the `population` CTE that `base` defines, in [$from, $to).
 * Use `oneSpan` only when each row key and session has one span. Trims narrow the first and
 * last millisecond of the requested window. Classified totals come first, then unclassified.
 */
export function readWork(
  db: Database,
  base: string,
  bindings: Bindings,
  options: WorkOptions = {}
): Work[] {
  const read = workRead(base, bindings, options);
  const totals = new Map<string, Work>();
  for (const row of db.query<HourRow, Bindings>(read.sql).all(bindings)) {
    const ms = hourAmount(row, read);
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
  const rows = [...totals.values()].filter(({ ms }) => ms > 0).sort(workOrder);
  const { unitsPerMs } = read;
  return unitsPerMs === 1 ? rows : rows.map((row) => ({ ...row, ms: row.ms / unitsPerMs }));
}

/** A work total in integer nanoseconds, as `readWork` gives it in milliseconds. */
export type WorkNs = { rowKey: string; state: string; classifier: string | null; ns: bigint };

/**
 * `readWork` without its division into milliseconds: the totals stay integer nanoseconds, summed
 * exactly, so a bound inside a millisecond keeps every nanosecond it cuts.
 */
export function readWorkNs(
  db: Database,
  base: string,
  bindings: Bindings,
  options: WorkOptions = {}
): WorkNs[] {
  const read = workRead(base, bindings, options);
  const scale = BigInt(1_000_000 / read.unitsPerMs);
  const totals = new Map<string, WorkNs>();
  for (const row of db.query<HourRow, Bindings>(read.sql).all(bindings)) {
    const ns = BigInt(hourAmount(row, read)) * scale;
    const key = `${row.rowKey}\u0000${row.state}\u0000${row.tag}`;
    const total = totals.get(key);
    if (total) total.ns += ns;
    else
      totals.set(key, {
        rowKey: row.rowKey,
        state: row.state,
        classifier: row.tag === "" ? null : row.tag,
        ns,
      });
  }
  return [...totals.values()].filter(({ ns }) => ns > 0n).sort(workOrder);
}
