import type { Database } from "bun:sqlite";
import type { Migration } from "../../model";
import { belongingPeriods } from "../../model/session-spans";
import {
  beginSummaryDayWrite,
  finishSummaryDayWrite,
  markSummaryDayFacts,
  markSummaryDayPeriods,
} from "./summary-days";
import {
  containsGroup as contained,
  possiblePair,
  unresolvedPair,
  verifiedPair,
} from "./summary-group-sql";
import { quarterHourMs as quarter } from "./window";

type Window = { from: number; to: number };

type CellState = { generation_id: string; core_id: string | null };

const scopePeriods = `scope_kind TEXT NOT NULL, scope_id TEXT NOT NULL, host TEXT NOT NULL,
  session_id TEXT NOT NULL, from_at INTEGER NOT NULL, to_at INTEGER NOT NULL,
  PRIMARY KEY (scope_kind, scope_id, host, session_id, from_at)`;
const jobKey = `scope_kind TEXT NOT NULL, scope_id TEXT NOT NULL, bucket_at INTEGER NOT NULL,
  PRIMARY KEY (scope_kind, scope_id, bucket_at)`;

export const summaryCellsMigration: Migration = {
  id: "agent-work.005",
  sql: `
    DROP TABLE agent_work_summaries;
    ALTER TABLE agent_work_generation ADD COLUMN cells_id TEXT;
    CREATE TABLE agent_work_summary_cells (
      scope_kind TEXT NOT NULL, scope_id TEXT NOT NULL, bucket_at INTEGER NOT NULL,
      kind TEXT NOT NULL, name TEXT NOT NULL, count INTEGER NOT NULL, timed INTEGER NOT NULL,
      duration_ms INTEGER, output_tokens INTEGER, recipients INTEGER NOT NULL, partial INTEGER NOT NULL,
      unresolved INTEGER NOT NULL,
      PRIMARY KEY (scope_kind, scope_id, bucket_at, kind, name)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX agent_work_summary_cells_at ON agent_work_summary_cells (bucket_at);
    CREATE TABLE agent_work_summary_periods (${scopePeriods}) WITHOUT ROWID, STRICT;
    CREATE INDEX agent_work_summary_periods_session ON agent_work_summary_periods (host, session_id, from_at);
    CREATE TABLE agent_work_summary_cell_state (singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
      generation_id TEXT NOT NULL) STRICT;
  `,
};

const matchingCellGeneration = `SELECT 1 FROM generation g
  JOIN agent_work_generation a ON a.id = g.id AND a.buckets_id = g.id AND a.cells_id = g.id
  JOIN agent_work_summary_cell_state s ON s.generation_id = g.id`;

export const summaryIssueProjectsMigration: Migration = {
  id: "agent-work.006",
  sql: `
    CREATE TABLE agent_work_summary_issue_projects (
      issue_key TEXT PRIMARY KEY NOT NULL, project TEXT NOT NULL
    ) WITHOUT ROWID, STRICT;
    INSERT INTO agent_work_summary_issue_projects
      SELECT issue_key, project FROM issues WHERE EXISTS (${matchingCellGeneration});
    UPDATE agent_work_generation SET cells_id = NULL WHERE NOT EXISTS (${matchingCellGeneration});
    DELETE FROM agent_work_summary_cell_state WHERE NOT EXISTS (${matchingCellGeneration});
  `,
};

function stageChangedSessions(db: Database) {
  db.exec(`CREATE TEMP TABLE IF NOT EXISTS agent_work_summary_changed_issues (
      issue_key TEXT PRIMARY KEY NOT NULL
    ) WITHOUT ROWID, STRICT;
    CREATE TEMP TABLE IF NOT EXISTS agent_work_summary_sessions (
      host TEXT NOT NULL, session_id TEXT NOT NULL, PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT;
    DELETE FROM temp.agent_work_summary_changed_issues;
    INSERT INTO temp.agent_work_summary_changed_issues
      SELECT p.issue_key FROM agent_work_summary_issue_projects p LEFT JOIN issues i USING (issue_key)
        WHERE i.project IS NOT p.project
      UNION ALL
      SELECT i.issue_key FROM issues i LEFT JOIN agent_work_summary_issue_projects p USING (issue_key)
        WHERE p.issue_key IS NULL;
    DELETE FROM temp.agent_work_summary_sessions;
    INSERT OR IGNORE INTO temp.agent_work_summary_sessions
      SELECT host, session_id FROM temp.agent_work_refresh_sessions
      UNION ALL
      SELECT m.host, m.session_id FROM temp.agent_work_summary_changed_issues d
        CROSS JOIN memberships m USING (issue_key)
      UNION ALL
      SELECT p.host, p.session_id FROM temp.agent_work_summary_changed_issues d
        CROSS JOIN agent_work_summary_periods p ON p.scope_kind = 'issue' AND p.scope_id = d.issue_key;`);
}

function stagePeriods(db: Database, generation: string, delta: boolean) {
  const filter = delta
    ? `WHERE (m.host, m.session_id) IN (SELECT host, session_id FROM temp.agent_work_summary_sessions)`
    : "";
  const issues = belongingPeriods(
    db,
    generation,
    `SELECT m.*, i.project FROM memberships m JOIN issues i USING (issue_key) ${filter}`,
    "issue"
  );
  db.run(`INSERT INTO temp.agent_work_next_summary_periods
    WITH issue_periods AS MATERIALIZED (
      SELECT issue_key, project, host, session_id, from_at, to_at FROM (${issues})
    ), unmerged AS (
      SELECT 'issue' AS scope_kind, issue_key AS scope_id, host, session_id, from_at, to_at FROM issue_periods
      UNION ALL SELECT 'project', project, host, session_id, from_at, to_at FROM issue_periods
      UNION ALL SELECT 'all', '', host, session_id, from_at, to_at FROM issue_periods
    ), ordered AS (
      SELECT *, max(to_at) OVER (PARTITION BY scope_kind, scope_id, host, session_id
        ORDER BY from_at, to_at ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS previous_end
      FROM unmerged
    ), islands AS (
      SELECT *, sum(previous_end IS NULL OR previous_end < from_at) OVER (
        PARTITION BY scope_kind, scope_id, host, session_id ORDER BY from_at, to_at ROWS UNBOUNDED PRECEDING) AS island
      FROM ordered
    ) SELECT scope_kind, scope_id, host, session_id, min(from_at), max(to_at)
      FROM islands GROUP BY scope_kind, scope_id, host, session_id, island`);
}

function markPeriodChanges(db: Database, { from, to }: Window) {
  const key = "scope_kind, scope_id, host, session_id";
  db.exec(`CREATE TEMP TABLE IF NOT EXISTS agent_work_summary_period_changes (
    scope_kind TEXT NOT NULL, scope_id TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
    lo INTEGER NOT NULL, hi INTEGER NOT NULL
  ) STRICT;
  DELETE FROM temp.agent_work_summary_period_changes;`);
  db.run(
    `INSERT INTO temp.agent_work_summary_period_changes
    WITH old AS MATERIALIZED (
      SELECT p.* FROM temp.agent_work_summary_sessions s
        CROSS JOIN agent_work_summary_periods p USING (host, session_id)
    ), edges AS (
      SELECT ${key}, from_at AS at, 1 AS delta FROM old
      UNION ALL SELECT ${key}, to_at, -1 FROM old
      UNION ALL SELECT ${key}, from_at, -1 FROM temp.agent_work_next_summary_periods
      UNION ALL SELECT ${key}, to_at, 1 FROM temp.agent_work_next_summary_periods
    ), points AS (
      SELECT ${key}, at, sum(delta) AS delta FROM edges GROUP BY ${key}, at
    ), bands AS (
      SELECT ${key}, max(?1, at) AS lo, min(?2, lead(at) OVER session_scope) AS hi,
        sum(delta) OVER session_scope AS difference FROM points
      WINDOW session_scope AS (PARTITION BY ${key} ORDER BY at)
    ) SELECT ${key}, lo, hi FROM bands WHERE difference <> 0 AND lo < hi`,
    [from, to]
  );
  db.run(`INSERT OR IGNORE INTO temp.agent_work_summary_jobs
    WITH RECURSIVE buckets AS (
      SELECT scope_kind, scope_id, lo - ((lo % ${quarter} + ${quarter}) % ${quarter}) AS bucket_at, hi
        FROM temp.agent_work_summary_period_changes
      UNION ALL SELECT scope_kind, scope_id, bucket_at + ${quarter}, hi
        FROM buckets WHERE bucket_at + ${quarter} < hi
    ) SELECT scope_kind, scope_id, bucket_at FROM buckets`);
}

function markFactChanges(db: Database, { from, to }: Window) {
  const scopes = (table: string) => `SELECT p.scope_kind, p.scope_id, d.bucket_at
    FROM temp.agent_work_refresh_quarters d CROSS JOIN ${table} p ON p.host = d.host AND p.session_id = d.session_id
      AND p.from_at < d.bucket_at + ${quarter} AND p.to_at > d.bucket_at
    WHERE d.bucket_at >= ?1 AND d.bucket_at < ?2`;
  db.run(
    `INSERT OR IGNORE INTO temp.agent_work_summary_jobs
    ${scopes("agent_work_summary_periods")} UNION ALL ${scopes("temp.agent_work_next_summary_periods")}`,
    [from, to]
  );
}

const overlap = "p.from_at <= e.last_at AND p.to_at > e.first_at";
const selected = "p.scope_kind, p.scope_id, q.bucket_at";
const groupKey = "scope_kind, scope_id, bucket_at";

function writeCells(db: Database, delta: boolean) {
  const quarters = "temp.agent_work_summary_quarters q";
  const period = (conditions: string) => `CROSS JOIN agent_work_summary_periods p ON ${conditions}`;
  const member = period(`p.host = e.host AND p.session_id = e.session_id AND ${overlap}`);
  const jobs = delta
    ? `CROSS JOIN temp.agent_work_summary_jobs j ON j.scope_kind = p.scope_kind
    AND j.scope_id = p.scope_id AND j.bucket_at = q.bucket_at`
    : "";
  db.run(`INSERT INTO agent_work_summary_cells
    SELECT ${selected}, e.kind, CASE WHEN e.kind IN ('command','model') THEN e.name ELSE '' END AS name,
      coalesce(sum(e.count) FILTER (WHERE ${contained}), 0), coalesce(sum(e.timed) FILTER (WHERE ${contained}), 0),
      sum(e.duration_ms) FILTER (WHERE ${contained}), sum(e.output_tokens) FILTER (WHERE ${contained}),
      0, max(NOT (${contained})), 0
    FROM ${quarters} CROSS JOIN agent_work_activity e ON e.bucket_at = q.bucket_at ${member} ${jobs}
    GROUP BY ${selected}, e.kind, 5`);
  db.run(`INSERT INTO agent_work_summary_cells
    SELECT ${selected}, 'subagent', '', count(*), 0, NULL, NULL, 0, 0, 0
    FROM ${quarters} CROSS JOIN agent_work_launches e
      ON e.started_at >= q.bucket_at AND e.started_at < q.bucket_at + ${quarter}
    ${period("p.host = e.host AND p.session_id = e.session_id AND p.from_at <= e.started_at AND p.to_at > e.started_at")}
    ${jobs} GROUP BY ${selected}`);
  db.run(`INSERT INTO agent_work_summary_cells
    WITH recipients AS (
      SELECT ${selected}, e.name, e.host, e.session_id,
        coalesce(sum(e.count) FILTER (WHERE ${contained}), 0) AS count, max(NOT (${contained})) AS partial
      FROM ${quarters} CROSS JOIN agent_work_deliveries e ON e.bucket_at = q.bucket_at ${member} ${jobs}
      GROUP BY ${selected}, e.name, e.host, e.session_id
    ) SELECT ${groupKey}, 'message', name, sum(count), 0, NULL, NULL, sum(count > 0), max(partial), 0
      FROM recipients GROUP BY ${groupKey}, name`);
  const endpoint = (
    peer: boolean
  ) => `SELECT ${selected}, e.host, e.session_id, e.name, e.channel, e.count,
      ${contained} AS contained, ${verifiedPair} AS verified, ${unresolvedPair} AS unresolved
    FROM ${quarters} CROSS JOIN agent_work_deliveries e ON e.bucket_at = q.bucket_at
    ${peer ? period(`p.host = e.peer_host AND p.session_id = e.peer_session AND ${overlap}`) : member}
    ${jobs} WHERE ${possiblePair}`;
  db.run(`INSERT INTO agent_work_summary_cells
    WITH candidates AS (${endpoint(false)} UNION ALL ${endpoint(true)}), pairs AS (
      SELECT ${groupKey}, max(count) AS count, max(contained) AS contained, max(verified) AS verified,
        max(NOT contained) AS overlaps_part, max(unresolved) AS unresolved FROM candidates
      GROUP BY ${groupKey}, host, session_id, name, channel
    ) SELECT ${groupKey}, 'between', '', coalesce(sum(count) FILTER (WHERE contained AND verified), 0),
      0, NULL, NULL, 0, max(NOT contained OR (unresolved AND overlaps_part)), max(unresolved)
      FROM pairs GROUP BY ${groupKey}`);
}

/** Replaces quarter cells only for scopes and times affected in this writer transaction. */
export function writeSummaryCells(
  db: Database,
  generation: string,
  window: Window,
  force: boolean,
  previousGeneration?: string | null
) {
  db.exec(`CREATE TEMP TABLE IF NOT EXISTS agent_work_next_summary_periods (${scopePeriods}) WITHOUT ROWID, STRICT;
    CREATE TEMP TABLE IF NOT EXISTS agent_work_summary_jobs (${jobKey}) WITHOUT ROWID, STRICT;
    CREATE TEMP TABLE IF NOT EXISTS agent_work_summary_quarters (bucket_at INTEGER PRIMARY KEY) WITHOUT ROWID, STRICT;
    DELETE FROM temp.agent_work_next_summary_periods;
    DELETE FROM temp.agent_work_summary_jobs;
    DELETE FROM temp.agent_work_summary_quarters;`);
  const state = db
    .query<CellState, []>(`SELECT s.generation_id, g.id AS core_id
    FROM agent_work_summary_cell_state s CROSS JOIN generation g`)
    .get();
  const delta =
    !force &&
    state !== null &&
    state.generation_id ===
      (previousGeneration === undefined ? state.core_id : previousGeneration) &&
    db
      .query<{ n: number }, []>(`SELECT count(*) AS n FROM sqlite_temp_schema
      WHERE name IN ('agent_work_refresh_sessions', 'agent_work_refresh_quarters')`)
      .get()?.n === 2;
  const days = beginSummaryDayWrite(db, generation, delta ? state.generation_id : null, window);

  if (delta) {
    stageChangedSessions(db);
    const changedPeriods = db.query("SELECT 1 FROM temp.agent_work_summary_sessions LIMIT 1").get();
    if (changedPeriods) {
      stagePeriods(db, generation, true);
      markPeriodChanges(db, window);
      if (days?.retained) markSummaryDayPeriods(db, days.retained);
    }
    markFactChanges(db, window);
    if (days?.retained) markSummaryDayFacts(db, days.retained);
    if (changedPeriods) {
      db.run(`DELETE FROM agent_work_summary_periods WHERE (host, session_id)
        IN (SELECT host, session_id FROM temp.agent_work_summary_sessions)`);
      db.run(
        "INSERT INTO agent_work_summary_periods SELECT * FROM temp.agent_work_next_summary_periods"
      );
    }
    db.run("DELETE FROM agent_work_summary_cells WHERE bucket_at < ? OR bucket_at >= ?", [
      window.from,
      window.to,
    ]);
    db.run(`DELETE FROM agent_work_summary_cells WHERE (scope_kind, scope_id, bucket_at)
      IN (SELECT scope_kind, scope_id, bucket_at FROM temp.agent_work_summary_jobs)`);
    db.run(
      "INSERT INTO temp.agent_work_summary_quarters SELECT DISTINCT bucket_at FROM temp.agent_work_summary_jobs"
    );
    db.exec(`DELETE FROM agent_work_summary_issue_projects
        WHERE issue_key IN (SELECT issue_key FROM temp.agent_work_summary_changed_issues);
      INSERT INTO agent_work_summary_issue_projects
        SELECT i.issue_key, i.project FROM temp.agent_work_summary_changed_issues d
        CROSS JOIN issues i USING (issue_key);`);
  } else {
    db.exec("DELETE FROM agent_work_summary_cells; DELETE FROM agent_work_summary_periods;");
    db.exec(`DELETE FROM agent_work_summary_issue_projects;
      INSERT INTO agent_work_summary_issue_projects SELECT issue_key, project FROM issues;`);
    stagePeriods(db, generation, false);
    db.run(
      "INSERT INTO agent_work_summary_periods SELECT * FROM temp.agent_work_next_summary_periods"
    );
    db.run(
      `INSERT INTO temp.agent_work_summary_quarters WITH RECURSIVE buckets(at) AS (
      SELECT ?1 WHERE ?1 < ?2 UNION ALL SELECT at + ${quarter} FROM buckets WHERE at + ${quarter} < ?2
    ) SELECT at FROM buckets`,
      [window.from, window.to]
    );
  }
  if (db.query("SELECT 1 FROM temp.agent_work_summary_quarters LIMIT 1").get())
    writeCells(db, delta);
  db.run(
    `INSERT INTO agent_work_summary_cell_state VALUES (1, ?) ON CONFLICT DO UPDATE SET generation_id = excluded.generation_id`,
    [generation]
  );
  db.run("UPDATE agent_work_generation SET cells_id = ?1 WHERE id = ?1 AND buckets_id = ?1", [
    generation,
  ]);
  if (days) finishSummaryDayWrite(db, generation, days);
}
