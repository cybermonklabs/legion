import type { Database } from "bun:sqlite";
import { workTimeClassification } from "../../shared/timeline";
import { belongingPeriods } from "./session-spans";
import { measuredWorkPeriods, workHourMs, workWithin } from "./work-sums";

export const workDayMs = 24 * workHourMs;

export const workComparisonMigrationSql = `
  CREATE TABLE project_work_day_falls (
    project TEXT NOT NULL, day INTEGER NOT NULL, generation_id TEXT NOT NULL,
    previous_ms INTEGER NOT NULL, current_ms INTEGER NOT NULL,
    PRIMARY KEY (project, day)
  ) WITHOUT ROWID, STRICT;
  CREATE TABLE project_work_day_losses (
    project TEXT NOT NULL, day INTEGER NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
    previous_ms INTEGER NOT NULL, current_ms INTEGER,
    PRIMARY KEY (project, day, host, session_id),
    FOREIGN KEY (project, day) REFERENCES project_work_day_falls (project, day) ON DELETE CASCADE
  ) WITHOUT ROWID, STRICT;
`;

export function prepareWorkComparison(db: Database) {
  db.run(`CREATE TEMP TABLE stage_project_work_periods (
    rowKey TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
    lo INTEGER NOT NULL, hi INTEGER NOT NULL, PRIMARY KEY (rowKey, lo)
  ) WITHOUT ROWID, STRICT`);
  db.run(`CREATE TEMP TABLE stage_project_work_days (
    side INTEGER NOT NULL, project TEXT NOT NULL, day INTEGER NOT NULL,
    host TEXT NOT NULL, session_id TEXT NOT NULL, active_ms INTEGER,
    PRIMARY KEY (side, project, day, host, session_id)
  ) WITHOUT ROWID, STRICT`);
  db.run(`CREATE TEMP TABLE stage_common_work_members (
    project TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
    PRIMARY KEY (project, host, session_id)
  ) WITHOUT ROWID, STRICT`);
}

export function stageCommonWorkMembers(db: Database) {
  db.run(`INSERT INTO stage_common_work_members
    SELECT i.project, m.host, m.session_id FROM memberships m JOIN issues i USING (issue_key)
    INTERSECT
    SELECT i.project, m.host, m.session_id FROM stage_memberships m JOIN stage_issues i USING (issue_key)`);
}

const activeStates = Object.entries(workTimeClassification.stateToPart)
  .filter(([, part]) => part === "work")
  .map(([state]) => state);

/**
 * Sums whole hours in SQLite and decodes only the hours at the edges of membership periods. The
 * periods are the spans of `generation`, which the read refuses when the spans describe another.
 */
export function stageProjectWorkDays(
  db: Database,
  from: number,
  to: number,
  side: 0 | 1,
  generation: string
) {
  const projectPeriods = belongingPeriods(
    db,
    generation,
    "SELECT m.*, i.project FROM memberships m JOIN issues i USING (issue_key)",
    "issue"
  );
  db.query<unknown, { from: number; to: number }>(`WITH RECURSIVE
    days(day) AS (SELECT $from UNION ALL SELECT day + ${workDayMs} FROM days WHERE day + ${workDayMs} < $to),
    periods AS MATERIALIZED (
      SELECT p.* FROM (${projectPeriods}) p JOIN stage_common_work_members USING (project, host, session_id)
    ),
    population AS MATERIALIZED (
      SELECT json_array(project, day, host, session_id) AS rowKey, host, session_id,
        max(periods.from_at, day) AS from_at, min(periods.to_at, day + ${workDayMs}) AS to_at
      FROM days CROSS JOIN periods ON periods.from_at < day + ${workDayMs} AND periods.to_at > day
    ), ${measuredWorkPeriods}
    INSERT INTO stage_project_work_periods SELECT * FROM work_measured`).run({ from, to });
  const activeWork = `w.host = p.host AND w.session_id = p.session_id
    AND w.classifier_tag = $classifier AND w.state IN (SELECT value FROM json_each($states))`;
  const classifier = workTimeClassification.classifierVersion;
  const states = JSON.stringify(activeStates);
  db.query<unknown, { side: number; classifier: string; states: string }>(`
    INSERT INTO stage_project_work_days
    SELECT $side, p.rowKey ->> 0, p.rowKey ->> 1, p.host, p.session_id, coalesce(sum(w.ms), 0)
    FROM stage_project_work_periods p LEFT JOIN work_hours w ON ${activeWork}
      AND w.hour >= (p.lo + ${workHourMs - 1}) / ${workHourMs} * ${workHourMs}
      AND w.hour <= p.hi - ${workHourMs}
    GROUP BY p.rowKey`).run({ side, classifier, states });
  const edgeHours = db.query<
    {
      rowKey: string;
      slope: number;
      edges: Uint8Array | null;
      lo: number;
      hi: number;
    },
    { classifier: string; states: string }
  >(`
    SELECT p.rowKey, w.slope, w.edges, max(p.lo - w.hour, 0) AS lo, min(p.hi - w.hour, ${workHourMs}) AS hi
    FROM stage_project_work_periods p CROSS JOIN work_hours w ON ${activeWork}
      AND w.hour > p.lo - ${workHourMs} AND w.hour < p.hi
      AND (w.hour < p.lo OR w.hour > p.hi - ${workHourMs})`);
  const addEdge = db.query<unknown, [number, number, string]>(`
    UPDATE stage_project_work_days SET active_ms = active_ms + ?1
    WHERE side = ?2 AND (project, day, host, session_id) = (?3 ->> 0, ?3 ->> 1, ?3 ->> 2, ?3 ->> 3)`);
  for (const { rowKey, slope, edges, lo, hi } of edgeHours.iterate({ classifier, states })) {
    const ms = workWithin(slope, edges, hi) - workWithin(slope, edges, lo);
    if (ms > 0) addEdge.run(ms, side, rowKey);
  }
  db.run("DELETE FROM stage_project_work_periods");
}

const sharedDays = `WITH shared AS (
  SELECT b.project, b.day, b.host, b.session_id, b.active_ms AS previous_ms, a.active_ms AS current_ms
  FROM stage_project_work_days b LEFT JOIN stage_project_work_days a
    ON a.side = 1 AND (a.project, a.day, a.host, a.session_id) = (b.project, b.day, b.host, b.session_id)
  WHERE b.side = 0
  UNION ALL
  SELECT a.project, a.day, a.host, a.session_id, NULL, a.active_ms
  FROM stage_project_work_days a
  WHERE a.side = 1 AND NOT EXISTS (
    SELECT 1 FROM stage_project_work_days b
    WHERE b.side = 0 AND (b.project, b.day, b.host, b.session_id) = (a.project, a.day, a.host, a.session_id)
  )
)`;

export function publishProjectWorkFalls(db: Database, generation: string) {
  db.run("DELETE FROM project_work_day_falls");
  db.run(
    `${sharedDays}
    INSERT INTO project_work_day_falls
    SELECT project, day, ?, sum(previous_ms), coalesce(sum(current_ms), 0)
    FROM shared GROUP BY project, day
    HAVING (sum(previous_ms) > 0 AND
      (sum(previous_ms) - coalesce(sum(current_ms), 0)) * 1000 > sum(previous_ms))
      OR count(*) FILTER (WHERE previous_ms > 0 AND coalesce(current_ms, 0) = 0) > 0`,
    [generation]
  );
  db.run(`${sharedDays}
    INSERT INTO project_work_day_losses
    SELECT s.project, s.day, s.host, s.session_id, s.previous_ms, s.current_ms
    FROM shared s JOIN project_work_day_falls f USING (project, day)
    WHERE s.previous_ms > coalesce(s.current_ms, 0)`);
  db.run("DELETE FROM stage_project_work_days");
  db.run("DELETE FROM stage_common_work_members");
}
