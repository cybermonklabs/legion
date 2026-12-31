import type { Database } from "bun:sqlite";
import { workTimeParts } from "../../../shared/timeline";
import { belongingPeriods } from "../../model/session-spans";
import {
  workHourMs as H,
  readWork,
  verifiedWorkCoverage,
  type Work,
  workWithin,
} from "../../model/work-sums";
import { type Bindings, scopeFilter } from "../../selection";

/** The role of a member row that records none. */
export const unrecordedRole = "(not recorded)";

/** `issue`, `project` and `experiment` name one target each; `all` has the empty target. */
export type TargetKind = "issue" | "project" | "all" | "experiment";

type Period = [number, number];
type HourPart = { state: string; classifier_tag: string; slope: number; edges: Uint8Array | null };

const ceilHour = (at: number) => Math.ceil(at / H) * H;
const floorHour = (at: number) => Math.floor(at / H) * H;

function merge(periods: Period[]): Period[] {
  periods.sort((a, b) => a[0] - b[0]);
  const merged: Period[] = [];
  for (const [from, to] of periods) {
    const last = merged.at(-1);
    if (last && from <= last[1]) last[1] = Math.max(last[1], to);
    else merged.push([from, to]);
  }
  return merged;
}
// The parts of [from, to) that are not whole hours: one segment inside a single hour, or at
// most one segment at each end.
function partialSegments(from: number, to: number): Period[] {
  const first = ceilHour(from);
  const last = floorHour(to);
  if (first > last) return [[from, to]];
  const segments: Period[] = [];
  if (from < first) segments.push([from, first]);
  if (last < to) segments.push([last, to]);
  return segments;
}

/**
 * Whether the prepared target rows belong to this generation and hold every tie and hour of a
 * window that starts at `from`. A fill in parts holds the newest part first: its rows cover a
 * window only from their checkpoint (`complete_from`).
 */
export function preparedTargets(db: Database, generation: string, from: number): boolean {
  const stamp = db
    .query<{ generation_id: string; complete_from: number | null }, []>(
      "SELECT generation_id, complete_from FROM timeline_work_generation"
    )
    .get();
  return (
    stamp?.generation_id === generation &&
    (stamp.complete_from === null || stamp.complete_from <= from)
  );
}

export function preparedScopeTargetsVisible(db: Database): boolean {
  const { sql: visible, bindings } = scopeFilter({ kind: "all" }, { issue: "tie.target" }, db);
  if (visible === "1") return true;
  return (
    db
      .query<{ retained: number }, Bindings>(
        `SELECT 1 AS retained FROM timeline_ties tie
        WHERE tie.kind = 'issue' AND NOT (${visible}) LIMIT 1`
      )
      .get(bindings) === null
  );
}

/** Stamps the prepared target rows with their generation and the start of their cover. */
export function stampTargets(db: Database, generation: string, completeFrom: number | null) {
  db.run(
    `INSERT INTO timeline_work_generation (singleton, generation_id, complete_from) VALUES (1, ?, ?)
     ON CONFLICT(singleton) DO UPDATE SET
       generation_id = excluded.generation_id, complete_from = excluded.complete_from`,
    [generation, completeFrom]
  );
}

type TieRow = [
  kind: TargetKind,
  target: string,
  host: string,
  session: string,
  from: number,
  to: number,
  workTo: number | null,
];

/**
 * One part of the target rows, read before anything is written. A part is [from, to): `from`
 * null has no lower bound (the oldest part), `to` null no upper bound (the newest part). Both
 * ends are whole hours, so no partial hour crosses from one part to the next.
 */
export interface TargetPart {
  from: number | null;
  to: number | null;
  ties: TieRow[];
  /** Ties that go on past `to`: each joins the newer part's row that starts at `to`. */
  joins: TieRow[];
  /** Work in the partial hours of the part's ties, by kind, target, hour, state and tag. */
  partial: Map<string, number>;
  /** Milliseconds spent reading every membership and work frontier: a part of any size does. */
  populationMs: number;
}

// Each target holds its member sessions' periods, merged per session so that a session counts
// once, and its state totals per UTC hour. `work_to` ends a period's work at the session's
// measured frontier; it is NULL for a session whose work is not counted. A part clips each
// merged period to its own hours, so the parts of a fill add up to the rows of one whole write.
// This function only reads, so all the reads of a write come before its first insert.
export function prepareTargetPart(
  db: Database,
  generation: string,
  from: number | null,
  to: number | null
): TargetPart {
  if ((from !== null && from % H !== 0) || (to !== null && to % H !== 0))
    throw new Error("A Timeline part starts and ends on a whole hour.");
  const started = performance.now();
  const ties = new Map<
    string,
    { kind: TargetKind; target: string; host: string; session: string; periods: Period[] }
  >();
  const add = (kind: TargetKind, target: string, host: string, session: string, period: Period) => {
    const key = `${kind}\u0000${target}\u0000${host}\u0000${session}`;
    const tie = ties.get(key);
    if (tie) tie.periods.push(period);
    else ties.set(key, { kind, target, host, session, periods: [period] });
  };
  type Row = {
    kind: "issue" | "experiment";
    target: string;
    project: string | null;
    host: string;
    session_id: string;
    from_at: number;
    to_at: number;
  };
  // The publish runs after the core stamps its session spans with `generation`.
  const { sql: visible, bindings } = scopeFilter({ kind: "all" }, { issue: "m.issue_key" }, db);
  const issues = belongingPeriods(
    db,
    generation,
    `SELECT m.*, i.project FROM memberships m JOIN issues i USING (issue_key) WHERE ${visible}`,
    "issue"
  );
  const experiments = belongingPeriods(
    db,
    generation,
    "SELECT * FROM experiment_memberships",
    "experiment"
  );
  for (const row of db
    .query<Row, Bindings>(
      `SELECT 'issue' AS kind, issue_key AS target, project, host, session_id, from_at, to_at
      FROM (${issues})
      UNION ALL
      SELECT 'experiment', experiment_id, NULL, host, session_id, from_at, to_at
      FROM (${experiments})`
    )
    .iterate(bindings)) {
    const period: Period = [row.from_at, row.to_at];
    add(row.kind, row.target, row.host, row.session_id, period);
    if (row.project !== null) {
      add("all", "", row.host, row.session_id, period);
      add("project", row.project, row.host, row.session_id, period);
    }
  }
  const frontier = new Map<string, { through: number; from: number | null; to: number | null }>();
  for (const row of db
    .query<
      {
        host: string;
        session_id: string;
        complete_through: number;
        retained_from: number | null;
        retained_to: number | null;
      },
      []
    >(`WITH ${verifiedWorkCoverage} SELECT * FROM verified_work_coverage`)
    .iterate())
    frontier.set(`${row.host}\u0000${row.session_id}`, {
      through: row.complete_through,
      from: row.retained_from,
      to: row.retained_to,
    });
  const populationMs = performance.now() - started;
  // A tie's partial hours decode the session's changes inside that hour. One session's
  // segments repeat across its issue, project and all-project ties, so decode each once.
  const hourParts = db.query<HourPart & { ms: number }, [string, string, number]>(
    "SELECT state, classifier_tag, ms, slope, edges FROM work_hours WHERE host = ? AND session_id = ? AND hour = ?"
  );
  const decoded = new Map<string, { state: string; tag: string; ms: number }[]>();
  const partial = new Map<string, number>();
  const rows: TieRow[] = [];
  const joins: TieRow[] = [];
  for (const tie of ties.values()) {
    const measured = frontier.get(`${tie.host}\u0000${tie.session}`);
    for (const [a, b] of merge(tie.periods)) {
      const lo = from === null ? a : Math.max(a, from);
      const hi = to === null ? b : Math.min(b, to);
      if (hi <= lo) continue;
      const workFrom = Math.max(lo, measured?.from ?? lo);
      const workTo =
        measured === undefined ? null : Math.min(hi, measured.through, measured.to ?? hi);
      (to !== null && b > to ? joins : rows).push([
        tie.kind,
        tie.target,
        tie.host,
        tie.session,
        lo,
        hi,
        workTo,
      ]);
      if (workTo === null || workTo <= workFrom) continue;
      for (const [segmentFrom, segmentTo] of partialSegments(workFrom, workTo)) {
        const hour = floorHour(segmentFrom);
        const key = `${tie.host}\u0000${tie.session}\u0000${segmentFrom}\u0000${segmentTo}`;
        let parts = decoded.get(key);
        if (parts === undefined) {
          parts = hourParts.all(tie.host, tie.session, hour).map((row) => ({
            state: row.state,
            tag: row.classifier_tag,
            ms:
              workWithin(row.slope, row.edges, segmentTo - hour) -
              workWithin(row.slope, row.edges, segmentFrom - hour),
          }));
          decoded.set(key, parts);
        }
        for (const part of parts) {
          if (part.ms <= 0) continue;
          const sum = `${tie.kind}\u0000${tie.target}\u0000${hour}\u0000${part.state}\u0000${part.tag}`;
          partial.set(sum, (partial.get(sum) ?? 0) + part.ms);
        }
      }
    }
  }
  return { from, to, ties: rows, joins, partial, populationMs };
}

/**
 * Writes a part that `prepareTargetPart` read: its ties, the whole hours inside its own hours,
 * and its partial-hour sums. A tie that goes on past the part's end joins the newer part's row,
 * which keeps that row's `work_to`, so a fill in parts ends with the rows of one whole write.
 */
export function writeTargetPart(db: Database, generation: string, part: TargetPart) {
  const insertTie = db.query("INSERT INTO timeline_ties VALUES (?, ?, ?, ?, ?, ?, ?)");
  for (const tie of part.ties) insertTie.run(...tie);
  const join = db.query(`UPDATE timeline_ties SET from_at = ?1
    WHERE kind = ?2 AND target = ?3 AND host = ?4 AND session_id = ?5 AND from_at = ?6`);
  for (const [kind, target, host, session, from] of part.joins)
    if (join.run(from, kind, target, host, session, part.to).changes !== 1)
      throw new Error("A Timeline part goes on with a tie that the newer part does not hold.");
  // Whole hours inside a tie's measured part add as stored. `+` keeps SQLite on the session's
  // own rows of `work_hours` for the part's bounds.
  db.run(
    `INSERT INTO timeline_target_hours
    SELECT t.kind, t.target, w.hour, w.state, w.classifier_tag, sum(w.ms)
    FROM timeline_ties t
    LEFT JOIN session_work_history h ON (h.host, h.session_id, h.generation_id) = (t.host, t.session_id, ?1)
    CROSS JOIN work_hours w ON w.host = t.host AND w.session_id = t.session_id
      AND w.hour >= (max(t.from_at, coalesce(h.from_at, t.from_at)) + ${H - 1}) / ${H} * ${H}
      AND w.hour <= t.work_to - ${H}
      AND +w.hour >= ?2 AND +w.hour < ?3
    WHERE t.from_at < ?3 AND t.to_at > ?2
    GROUP BY t.kind, t.target, w.hour, w.state, w.classifier_tag`,
    [generation, part.from ?? Number.MIN_SAFE_INTEGER, part.to ?? Number.MAX_SAFE_INTEGER]
  );
  const upsert = db.query(`INSERT INTO timeline_target_hours VALUES (?, ?, ?, ?, ?, ?)
    ON CONFLICT DO UPDATE SET ms = ms + excluded.ms`);
  for (const [key, ms] of part.partial) {
    const [kind, target, hour, state, tag] = key.split("\u0000") as [
      string,
      string,
      string,
      string,
      string,
    ];
    upsert.run(kind, target, Number(hour), state, tag, ms);
  }
}

/**
 * The read of a window's partial hours: each tie's measured part that the segment meets, with the
 * session's stored hour. A project or all projects ties most sessions, so the read starts from the
 * hour's rows; a list of issues or experiments ties few, so it starts from their ties. Parameters:
 * segment start and end, hour, kind, JSON list of targets.
 */
export function targetEdgeSql(kind: TargetKind): string {
  const measuredFrom = "max(t.from_at, coalesce(h.from_at, t.from_at))";
  const history = `LEFT JOIN session_work_history h
    ON (h.host, h.session_id) = (t.host, t.session_id) AND h.generation_id = (SELECT id FROM generation)`;
  const columns = `t.target, w.state, w.classifier_tag, w.slope, w.edges, w.hour,
      max(?1, ${measuredFrom}) AS lo, min(?2, t.work_to) AS hi`;
  const overlap = `t.work_to > ?1 AND t.work_to > ${measuredFrom} AND ${measuredFrom} < ?2`;
  return kind === "all" || kind === "project"
    ? `SELECT ${columns} FROM work_hours w CROSS JOIN timeline_ties t
        ON t.kind = ?4 AND t.host = w.host AND t.session_id = w.session_id
        ${history} WHERE w.hour = ?3 AND t.target = ?5 ->> '$[0]' AND ${overlap}`
    : `SELECT ${columns} FROM json_each(?5) k CROSS JOIN timeline_ties t
          ON t.kind = ?4 AND t.target = k.value
        ${history}
        CROSS JOIN work_hours w ON w.host = t.host AND w.session_id = t.session_id AND w.hour = ?3
        WHERE ${overlap}`;
}

/** Work per target in [from, to), in the order `readWork` returns it, or undefined when the
 * prepared sums belong to another generation or do not yet cover `from`. */
export function targetWork(
  db: Database,
  generation: string,
  kind: TargetKind,
  targets: readonly string[],
  from: number,
  to: number
): Work[] | undefined {
  if (!preparedTargets(db, generation, from)) return undefined;
  if ((kind === "all" || kind === "project") && targets.length !== 1)
    throw new Error("A project or all-project read names one target.");
  const totals = new Map<string, Work>();
  const add = (rowKey: string, state: string, tag: string, ms: number) => {
    if (ms <= 0) return;
    const key = `${rowKey}\u0000${state}\u0000${tag}`;
    const total = totals.get(key);
    if (total) total.ms += ms;
    else totals.set(key, { rowKey, state, classifier: tag === "" ? null : tag, ms });
  };
  const list = JSON.stringify(targets);
  if (ceilHour(from) < floorHour(to)) {
    for (const row of db
      .query<
        { target: string; state: string; tag: string; ms: number },
        [string, string, number, number]
      >(
        `SELECT target, state, classifier_tag AS tag, sum(ms) AS ms FROM timeline_target_hours
        WHERE kind = ? AND target IN (SELECT value FROM json_each(?)) AND hour >= ? AND hour < ?
        GROUP BY target, state, classifier_tag`
      )
      .all(kind, list, ceilHour(from), floorHour(to)))
      add(row.target, row.state, row.tag, row.ms);
  }
  const edge = db.query<
    HourPart & { target: string; hour: number; lo: number; hi: number },
    [number, number, number, string, string]
  >(targetEdgeSql(kind));
  for (const [a, b] of partialSegments(from, to)) {
    for (const row of edge.all(a, b, floorHour(a), kind, list))
      add(
        row.target,
        row.state,
        row.classifier_tag,
        workWithin(row.slope, row.edges, row.hi - row.hour) -
          workWithin(row.slope, row.edges, row.lo - row.hour)
      );
  }
  const compare = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);
  return [...totals.values()].sort(
    (a, b) =>
      Number(a.classifier === null) - Number(b.classifier === null) ||
      compare(a.rowKey, b.rowKey) ||
      compare(a.state, b.state) ||
      compare(a.classifier ?? "", b.classifier ?? "")
  );
}

/** Rolling windows whose ranking is stored at publish, in hours: the last day and 7 days. */
export const rankedWindowHours = [24, 168] as const;

/** Active effort (model and tools) of each row key in `work`, in whole milliseconds. */
export function effortByKey(work: readonly Work[]): Map<string, number> {
  const byKey = new Map<string, Work[]>();
  for (const row of work) {
    const entries = byKey.get(row.rowKey);
    if (entries) entries.push(row);
    else byKey.set(row.rowKey, [row]);
  }
  return new Map(
    [...byKey].map(([key, entries]) => [key, Math.round(workTimeParts(entries)?.work ?? 0)])
  );
}

/**
 * Stores the active effort of each issue, experiment and experiment role in the rolling windows
 * that end at `to`. It clips their start to the generation's start, like a rolling selection,
 * and stamps each window with the generation. A part of a fill stores only the windows it
 * completes and leaves rankings that this generation already published in place.
 */
export function publishTargetRanks(db: Database, generation: string, start: number, to: number) {
  const insert = db.query("INSERT INTO timeline_target_ranks VALUES (?, ?, ?, ?, ?)");
  const stored = db.query<{ n: number }, [number, number, string]>(
    "SELECT count(*) AS n FROM timeline_rank_windows WHERE from_at = ? AND to_at = ? AND generation_id = ?"
  );
  const windows = new Set(
    rankedWindowHours.map((hours) => Math.max(start, to - hours * 3_600_000))
  );
  for (const from of windows) {
    if (!preparedTargets(db, generation, from) || stored.get(from, to, generation)?.n) continue;
    for (const kind of ["issue", "experiment"] as const) {
      const targets = db
        .query<{ target: string }, [string]>(
          "SELECT DISTINCT target FROM timeline_ties WHERE kind = ?"
        )
        .all(kind)
        .map(({ target }) => target);
      const work = targetWork(db, generation, kind, targets, from, to) ?? [];
      for (const [target, ms] of effortByKey(work))
        if (ms > 0) insert.run(from, to, kind, target, ms);
    }
    publishRoleRanks(db, generation, from, to);
    db.run("INSERT INTO timeline_rank_windows VALUES (?, ?, ?)", [from, to, generation]);
  }
}

function publishRoleRanks(db: Database, generation: string, from: number, to: number) {
  const insert = db.query("INSERT INTO timeline_role_ranks VALUES (?, ?, ?, ?, ?)");
  const members = belongingPeriods(
    db,
    generation,
    "SELECT * FROM experiment_memberships",
    "experiment"
  );
  const work = readWork(
    db,
    `WITH population AS (
      SELECT json_array(experiment_id, coalesce(role, $unknown)) AS rowKey,
        host, session_id, from_at, to_at
      FROM (${members})
    )`,
    { from, to, unknown: unrecordedRole },
    { oneSpan: true }
  );
  for (const [key, ms] of effortByKey(work)) {
    if (ms <= 0) continue;
    const [experiment, role] = JSON.parse(key) as [string, string];
    insert.run(from, to, experiment, role, ms);
  }
  db.run("INSERT INTO timeline_role_rank_windows VALUES (?, ?, ?)", [from, to, generation]);
}

/**
 * The stored effort of each role of `experiment` in [from, to) with any, or undefined when no
 * role ranking of this generation covers exactly that window. A role not in the map has none.
 */
export function storedRoleEffort(
  db: Database,
  generation: string,
  experiment: string,
  from: number,
  to: number
): Map<string, number> | undefined {
  const covered = db
    .query<{ n: number }, [number, number, string]>(
      "SELECT count(*) AS n FROM timeline_role_rank_windows WHERE from_at = ? AND to_at = ? AND generation_id = ?"
    )
    .get(from, to, generation);
  if (!covered?.n) return undefined;
  const rows = db
    .query<{ role: string; work_ms: number }, [number, number, string]>(
      "SELECT role, work_ms FROM timeline_role_ranks WHERE from_at = ? AND to_at = ? AND experiment_id = ?"
    )
    .all(from, to, experiment);
  return new Map(rows.map(({ role, work_ms }) => [role, work_ms]));
}

/**
 * The stored effort of `targets` in [from, to), zero for a target with none, or undefined when
 * no ranking of this generation covers exactly that window.
 */
export function storedEffort(
  db: Database,
  generation: string,
  kind: "issue" | "experiment",
  targets: readonly string[],
  from: number,
  to: number
): Map<string, number> | undefined {
  const tables = db
    .query<{ n: number }, []>(
      "SELECT count(*) AS n FROM sqlite_schema WHERE type = 'table' AND name = 'timeline_rank_windows'"
    )
    .get();
  if (!tables?.n) return undefined;
  const covered = db
    .query<{ n: number }, [number, number, string]>(
      "SELECT count(*) AS n FROM timeline_rank_windows WHERE from_at = ? AND to_at = ? AND generation_id = ?"
    )
    .get(from, to, generation);
  if (!covered?.n) return undefined;
  const effort = new Map(targets.map((target) => [target, 0]));
  for (const { target, work_ms } of db
    .query<{ target: string; work_ms: number }, [number, number, string, string]>(
      `SELECT target, work_ms FROM timeline_target_ranks
      WHERE from_at = ? AND to_at = ? AND kind = ? AND target IN (SELECT value FROM json_each(?))`
    )
    .all(from, to, kind, JSON.stringify(targets)))
    effort.set(target, work_ms);
  return effort;
}
