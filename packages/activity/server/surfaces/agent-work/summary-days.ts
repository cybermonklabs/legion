import type { Database } from "bun:sqlite";
import type { Migration } from "../../model";
import type { Bindings } from "../../selection";
import { containsGroup } from "./summary-group-sql";
import { quarterHourMs } from "./window";

type Window = { from: number; to: number };
type DayRefresh = { window: Window; retained: Window | null; rolesCurrent: number };
const dayMs = 24 * 60 * 60 * 1000;
const dayKey = "scope_kind, scope_id, day_at, host, session_id";
const dayColumns = `scope_kind TEXT NOT NULL, scope_id TEXT NOT NULL, day_at INTEGER NOT NULL,
  host TEXT NOT NULL, session_id TEXT NOT NULL`;

export const summaryDaysMigration: Migration = {
  id: "agent-work.010",
  sql: `CREATE TABLE agent_work_summary_days (
    ${dayColumns}, launches INTEGER NOT NULL, compactions INTEGER NOT NULL,
    command_starts INTEGER NOT NULL, launch_roles TEXT NOT NULL,
    PRIMARY KEY (${dayKey})
  ) WITHOUT ROWID, STRICT;
  CREATE INDEX agent_work_summary_days_at ON agent_work_summary_days (day_at);
  CREATE TABLE agent_work_summary_day_state (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1), generation_id TEXT NOT NULL,
    from_at INTEGER NOT NULL, to_at INTEGER NOT NULL, roles_current INTEGER NOT NULL
  ) STRICT;`,
};

function wholeDays({ from, to }: Window): Window {
  const first = Math.ceil(from / dayMs) * dayMs;
  return { from: first, to: Math.max(first, Math.floor(to / dayMs) * dayMs) };
}

function floorSql(at: string, step: number) {
  return `(${at} - ((${at} % ${step} + ${step}) % ${step}))`;
}

function hasDaySchema(db: Database) {
  return (
    db
      .query<{ n: number }, []>(`SELECT count(*) AS n FROM sqlite_schema
    WHERE type = 'table' AND name IN ('agent_work_summary_days', 'agent_work_summary_day_state')`)
      .get()?.n === 2
  );
}

/** Returns whole days that were prepared for the same facts and periods as this read. */
export function currentSummaryDays(
  db: Database,
  generation: string,
  selection: Window
): Window | null {
  const days = wholeDays(selection);
  if (days.from >= days.to || !hasDaySchema(db)) return null;
  const current = db
    .query(`SELECT 1 FROM agent_work_summary_day_state d
    JOIN agent_work_generation a ON a.id = d.generation_id AND a.buckets_id = a.id AND a.cells_id = a.id
    JOIN generation g ON g.id = a.id
    WHERE g.id = ?1 AND d.from_at <= ?2 AND d.to_at >= ?3
      AND d.roles_current = (a.launch_roles_id IS a.id)`)
    .get(generation, days.from, days.to);
  return current ? days : null;
}

/** Prepares to retain the unchanged whole days from the previous cell generation. */
export function beginSummaryDayWrite(
  db: Database,
  generation: string,
  previousGeneration: string | null,
  quarters: Window
): DayRefresh | null {
  if (!hasDaySchema(db)) return null;
  const facts = db
    .query<{ rolesCurrent: number }, [string]>(`SELECT launch_roles_id IS id AS rolesCurrent
    FROM agent_work_generation WHERE id = ?1 AND buckets_id = ?1`)
    .get(generation);
  if (!facts) return null;
  const window = wholeDays(quarters);
  const { rolesCurrent } = facts;
  const previous =
    previousGeneration === null
      ? null
      : db
          .query<Window, [string, number]>(`SELECT from_at AS "from", to_at AS "to"
      FROM agent_work_summary_day_state WHERE generation_id = ?1 AND roles_current = ?2`)
          .get(previousGeneration, rolesCurrent);
  if (previous === null) return { window, retained: null, rolesCurrent };
  const retained = {
    from: Math.max(window.from, previous.from),
    to: Math.min(window.to, previous.to),
  };
  if (retained.from >= retained.to) return { window, retained: null, rolesCurrent };
  db.exec(`CREATE TEMP TABLE IF NOT EXISTS agent_work_summary_day_jobs (
    ${dayColumns}, PRIMARY KEY (${dayKey})
  ) WITHOUT ROWID, STRICT;
  DELETE FROM temp.agent_work_summary_day_jobs;`);
  return { window, retained, rolesCurrent };
}

/** Marks host/session days whose old or new membership periods cover a changed quarter. */
export function markSummaryDayFacts(db: Database, { from, to }: Window) {
  const launchTables =
    db
      .query<{ n: number }, []>(`SELECT count(*) AS n FROM sqlite_temp_schema
    WHERE name IN ('agent_work_old_launches', 'agent_work_next_launches')`)
      .get()?.n === 2;
  const roleChanges = launchTables
    ? `UNION SELECT host, session_id, ${floorSql("started_at", quarterHourMs)}
    FROM temp.agent_work_old_launches
    UNION SELECT host, session_id, ${floorSql("started_at", quarterHourMs)}
    FROM temp.agent_work_next_launches`
    : "";
  const affected = (
    table: string
  ) => `SELECT p.scope_kind, p.scope_id, ${floorSql("d.bucket_at", dayMs)},
    d.host, d.session_id FROM changed d CROSS JOIN ${table} p
      ON p.host = d.host AND p.session_id = d.session_id
      AND p.from_at < d.bucket_at + ${quarterHourMs} AND p.to_at > d.bucket_at
    WHERE d.bucket_at >= ?1 AND d.bucket_at < ?2`;
  db.run(
    `INSERT OR IGNORE INTO temp.agent_work_summary_day_jobs
    WITH changed AS MATERIALIZED (
      SELECT host, session_id, bucket_at FROM temp.agent_work_refresh_quarters ${roleChanges}
    ) ${affected("agent_work_summary_periods")} UNION ALL ${affected("temp.agent_work_next_summary_periods")}`,
    [from, to]
  );
}

/** Marks host/session days in the symmetric difference of old and new periods. */
export function markSummaryDayPeriods(db: Database, { from, to }: Window) {
  db.run(
    `INSERT OR IGNORE INTO temp.agent_work_summary_day_jobs
    WITH RECURSIVE days(scope_kind, scope_id, day_at, host, session_id, hi) AS (
      SELECT scope_kind, scope_id, ${floorSql("max(lo, ?1)", dayMs)}, host, session_id, min(hi, ?2)
      FROM temp.agent_work_summary_period_changes WHERE lo < ?2 AND hi > ?1
      UNION ALL SELECT scope_kind, scope_id, day_at + ${dayMs}, host, session_id, hi
      FROM days WHERE day_at + ${dayMs} < hi
    ) SELECT ${dayKey} FROM days`,
    [from, to]
  );
}

function writeRows(db: Database, rolesCurrent: number, range: Window | null) {
  const scopeKey = (
    at: string
  ) => `p.scope_kind, p.scope_id, ${range ? floorSql(at, dayMs) : "j.day_at"}
    AS day_at, e.host, e.session_id`;
  const group = (table: string, at: string, contains: string) =>
    range
      ? `FROM ${table} e CROSS JOIN agent_work_summary_periods p
        ON p.host = e.host AND p.session_id = e.session_id AND ${contains}`
      : `FROM temp.agent_work_summary_day_jobs j CROSS JOIN agent_work_summary_periods p
        ON p.scope_kind = j.scope_kind AND p.scope_id = j.scope_id AND p.host = j.host
        AND p.session_id = j.session_id AND p.from_at < j.day_at + ${dayMs} AND p.to_at > j.day_at
      CROSS JOIN ${table} e ON e.host = j.host AND e.session_id = j.session_id
        AND ${at} >= j.day_at AND ${at} < j.day_at + ${dayMs} AND ${contains}`;
  const inRange = (at: string) => (range ? `${at} >= $from AND ${at} < $to` : "1");
  const launchTime = "e.started_at";
  const launchPeriod = "p.from_at <= e.started_at AND p.to_at > e.started_at";
  const bucketTime = "e.bucket_at";
  db.query<unknown, Bindings>(
    `INSERT INTO agent_work_summary_days
    WITH role_counts AS (
      SELECT ${scopeKey(launchTime)}, coalesce(r.role, e.name) AS role, count(*) AS count
      ${group("agent_work_launches", launchTime, launchPeriod)}
      LEFT JOIN agent_work_launch_roles r ON $rolesCurrent AND r.host = e.host
        AND r.session_id = e.session_id AND r.child_session = e.child_session
      WHERE ${inRange(launchTime)}
      GROUP BY 1, 2, 3, 4, 5, 6
    ), counted AS (
      SELECT ${dayKey}, sum(count) AS launches, 0 AS compactions, 0 AS command_starts,
        json_group_object(role, count) AS launch_roles FROM role_counts GROUP BY ${dayKey}
      UNION ALL
      SELECT ${scopeKey(bucketTime)}, 0,
        coalesce(sum(e.count) FILTER (WHERE e.kind = 'compaction'), 0),
        coalesce(sum(e.count) FILTER (WHERE e.kind = 'command'), 0), NULL
      ${group("agent_work_activity", bucketTime, containsGroup)}
      WHERE ${inRange(bucketTime)} AND e.kind IN ('command', 'compaction')
      GROUP BY 1, 2, 3, 4, 5
    ) SELECT ${dayKey}, sum(launches), sum(compactions), sum(command_starts), coalesce(max(launch_roles), '{}')
      FROM counted GROUP BY ${dayKey}`
  ).run({ ...range, rolesCurrent });
}

/** Publishes whole-day rows after their periods, facts and quarter cells have been written. */
export function finishSummaryDayWrite(db: Database, generation: string, refresh: DayRefresh) {
  const { window, retained, rolesCurrent } = refresh;
  if (retained === null) {
    db.run("DELETE FROM agent_work_summary_days");
    if (window.from < window.to) writeRows(db, rolesCurrent, window);
  } else {
    db.run("DELETE FROM agent_work_summary_days WHERE day_at < ? OR day_at >= ?", [
      retained.from,
      retained.to,
    ]);
    if (db.query("SELECT 1 FROM temp.agent_work_summary_day_jobs LIMIT 1").get()) {
      db.run(`DELETE FROM agent_work_summary_days WHERE (${dayKey})
        IN (SELECT ${dayKey} FROM temp.agent_work_summary_day_jobs)`);
      writeRows(db, rolesCurrent, null);
    }
    if (window.from < retained.from)
      writeRows(db, rolesCurrent, { from: window.from, to: retained.from });
    if (retained.to < window.to) writeRows(db, rolesCurrent, { from: retained.to, to: window.to });
  }
  db.run(
    `INSERT INTO agent_work_summary_day_state VALUES (1, ?1, ?2, ?3, ?4)
    ON CONFLICT (singleton) DO UPDATE SET generation_id = excluded.generation_id,
      from_at = excluded.from_at, to_at = excluded.to_at, roles_current = excluded.roles_current`,
    [generation, window.from, window.to, rolesCurrent]
  );
}
