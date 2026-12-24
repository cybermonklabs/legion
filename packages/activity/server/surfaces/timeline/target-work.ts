import type { Database } from "bun:sqlite";
import { experimentOverlap } from "../../model/experiments";
import { workHourMs as H, type Work, workWithin } from "../../model/work-sums";
import { issueMembershipOverlap } from "./prepared-density";

/** The rule that puts a member in a window: experiment records with only a start count only from
 * that start. */
export const memberOverlap = (kind: TargetKind) =>
  kind === "experiment" ? experimentOverlap : issueMembershipOverlap;

// A session's work counts toward a target only while the session is tied to it. A tie without a
// dated period lasts the whole session. Each tie is clipped to the generation and to the
// session's measured frontier at write time, and one session's periods for one target merge,
// so the session counts once.
export const targetWorkMigrationSql = `
  DROP TABLE IF EXISTS timeline_prepared_work;
  DROP TABLE IF EXISTS timeline_work_windows;
  CREATE TABLE timeline_work_generation (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1), generation_id TEXT NOT NULL
  ) STRICT;
  CREATE TABLE timeline_ties (
    kind TEXT NOT NULL, target TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
    from_at INTEGER NOT NULL, to_at INTEGER NOT NULL CHECK (to_at > from_at),
    PRIMARY KEY (kind, target, host, session_id, from_at)
  ) WITHOUT ROWID, STRICT;
  CREATE INDEX timeline_ties_session ON timeline_ties (kind, host, session_id);
  CREATE TABLE timeline_target_hours (
    kind TEXT NOT NULL, target TEXT NOT NULL, hour INTEGER NOT NULL,
    state TEXT NOT NULL, classifier_tag TEXT NOT NULL, ms INTEGER NOT NULL,
    PRIMARY KEY (kind, target, hour, state, classifier_tag)
  ) WITHOUT ROWID, STRICT;
  CREATE TABLE timeline_target_members (
    kind TEXT NOT NULL, target TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
    started_at INTEGER NOT NULL, ended_at INTEGER, complete_through INTEGER,
    PRIMARY KEY (kind, target, host, session_id, started_at)
  ) WITHOUT ROWID, STRICT;
`;

/** `issue`, `project` and `experiment` name one target each; `all` has the empty target. */
export type TargetKind = "issue" | "project" | "all" | "experiment";

// A tie whose only evidence is a claim lasts the claim's recorded period. Title, folder, parent
// and experiment evidence tie the whole session, so those periods are unbounded (NULL), also when
// a claim adds to them. `alias` names a memberships row.
const claimOnly = (alias: string) => `${alias}.evidence = '["claim"]'`;
export const tiedFrom = (alias: string) =>
  `CASE WHEN ${claimOnly(alias)} THEN ${alias}.started_at END`;
export const tiedTo = (alias: string) => `CASE WHEN ${claimOnly(alias)} THEN ${alias}.ended_at END`;
export const tiedPeriod = (
  evidence: readonly string[],
  startedAt: number,
  endedAt: number | null
): [number | null, number | null] =>
  evidence.length === 1 && evidence[0] === "claim" ? [startedAt, endedAt] : [null, null];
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

export function publishTargetWork(db: Database, generation: string, from: number, to: number) {
  db.run("DELETE FROM timeline_ties");
  db.run("DELETE FROM timeline_target_hours");
  db.run("DELETE FROM timeline_target_members");
  // Every member session per target, certified or not, for the session and coverage counts.
  db.run(`INSERT INTO timeline_target_members
    WITH members AS (
      SELECT m.issue_key, i.project, m.host, m.session_id, m.started_at, m.ended_at, c.complete_through
      FROM memberships m JOIN issues i USING (issue_key)
      LEFT JOIN session_work_coverage c USING (host, session_id)
    )
    SELECT 'issue', issue_key, host, session_id, started_at, ended_at, complete_through FROM members
    UNION ALL
    SELECT 'project', project, host, session_id, started_at, ended_at, complete_through FROM members
    WHERE project IS NOT NULL
    UNION ALL
    SELECT 'all', '', host, session_id, started_at, ended_at, complete_through FROM members
    UNION ALL
    SELECT 'experiment', e.experiment_id, e.host, e.session_id, e.started_at, e.ended_at, c.complete_through
    FROM experiment_memberships e LEFT JOIN session_work_coverage c USING (host, session_id)
    WHERE true
    ON CONFLICT DO UPDATE SET ended_at =
      CASE WHEN ended_at IS NULL OR excluded.ended_at IS NULL THEN NULL ELSE max(ended_at, excluded.ended_at) END`);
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
    started_at: number | null;
    ended_at: number | null;
    through: number;
  };
  for (const row of db
    .query<Row, []>(
      `SELECT 'issue' AS kind, m.issue_key AS target, i.project, m.host, m.session_id,
        ${tiedFrom("m")} AS started_at, ${tiedTo("m")} AS ended_at, c.complete_through AS through
      FROM memberships m JOIN issues i USING (issue_key)
      JOIN session_work_coverage c USING (host, session_id)
      UNION ALL
      SELECT 'experiment', e.experiment_id, NULL, e.host, e.session_id, NULL, NULL, c.complete_through
      FROM experiment_memberships e JOIN session_work_coverage c USING (host, session_id)`
    )
    .iterate()) {
    const period: Period = [
      Math.max(from, row.started_at ?? from),
      Math.min(to, row.through, row.ended_at ?? Number.POSITIVE_INFINITY),
    ];
    if (period[1] <= period[0]) continue;
    add(row.kind, row.target, row.host, row.session_id, period);
    if (row.kind === "issue") {
      add("all", "", row.host, row.session_id, period);
      if (row.project !== null) add("project", row.project, row.host, row.session_id, period);
    }
  }
  const insertTie = db.query("INSERT INTO timeline_ties VALUES (?, ?, ?, ?, ?, ?)");
  for (const tie of ties.values()) {
    tie.periods = merge(tie.periods);
    for (const [a, b] of tie.periods)
      insertTie.run(tie.kind, tie.target, tie.host, tie.session, a, b);
  }
  // Whole hours inside a tie add as stored.
  db.run(`INSERT INTO timeline_target_hours
    SELECT t.kind, t.target, w.hour, w.state, w.classifier_tag, sum(w.ms)
    FROM timeline_ties t CROSS JOIN work_hours w ON w.host = t.host AND w.session_id = t.session_id
      AND w.hour >= (t.from_at + ${H - 1}) / ${H} * ${H} AND w.hour <= t.to_at - ${H}
    GROUP BY t.kind, t.target, w.hour, w.state, w.classifier_tag`);
  // A tie's partial hours decode the session's changes inside that hour. One session's
  // segments repeat across its issue, project and all-project ties, so decode each once.
  const hourParts = db.query<HourPart & { ms: number }, [string, string, number]>(
    "SELECT state, classifier_tag, ms, slope, edges FROM work_hours WHERE host = ? AND session_id = ? AND hour = ?"
  );
  const decoded = new Map<string, { state: string; tag: string; ms: number }[]>();
  const partial = new Map<string, number>();
  for (const tie of ties.values()) {
    for (const [a, b] of tie.periods) {
      for (const [lo, hi] of partialSegments(a, b)) {
        const hour = floorHour(lo);
        const key = `${tie.host}\u0000${tie.session}\u0000${lo}\u0000${hi}`;
        let parts = decoded.get(key);
        if (parts === undefined) {
          parts = hourParts.all(tie.host, tie.session, hour).map((row) => ({
            state: row.state,
            tag: row.classifier_tag,
            ms:
              workWithin(row.slope, row.edges, hi - hour) -
              workWithin(row.slope, row.edges, lo - hour),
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
  const upsert = db.query(`INSERT INTO timeline_target_hours VALUES (?, ?, ?, ?, ?, ?)
    ON CONFLICT DO UPDATE SET ms = ms + excluded.ms`);
  for (const [key, ms] of partial) {
    const [kind, target, hour, state, tag] = key.split("\u0000") as [
      string,
      string,
      string,
      string,
      string,
    ];
    upsert.run(kind, target, Number(hour), state, tag, ms);
  }
  db.run(
    `INSERT INTO timeline_work_generation VALUES (1, ?)
     ON CONFLICT(singleton) DO UPDATE SET generation_id = excluded.generation_id`,
    [generation]
  );
}

export type TargetCounts = {
  rowKey: string;
  sessions: number;
  partialWorkSessions: number;
  activityThrough: number | null;
};

/** Member sessions per target whose membership overlaps [from, to), each once, or undefined when
 * the prepared rows belong to another generation. */
export function targetCounts(
  db: Database,
  generation: string,
  kind: TargetKind,
  targets: readonly string[],
  from: number,
  to: number
): TargetCounts[] | undefined {
  const stamp = db
    .query<{ generation_id: string }, []>("SELECT generation_id FROM timeline_work_generation")
    .get();
  if (stamp?.generation_id !== generation) return undefined;
  return db
    .query<TargetCounts, Record<string, number | string>>(
      `WITH transcript AS MATERIALIZED (
        SELECT host, max(complete_through) AS through FROM coverage
        WHERE source = 'transcripts' GROUP BY host
      ), sessions AS (
        SELECT target, host, session_id, max(complete_through) AS complete_through
        FROM timeline_target_members
        WHERE kind = $kind AND target IN (SELECT value FROM json_each($targets))
          AND ${memberOverlap(kind)}
        GROUP BY target, host, session_id
      )
      -- The last observed event is not proof that the session has ended.
      SELECT target AS rowKey, count(*) AS sessions,
        count(*) FILTER (
          WHERE t.through IS NULL OR s.complete_through IS NULL OR s.complete_through < $to
        ) AS partialWorkSessions,
        CASE WHEN count(*) = count(t.through) THEN min(t.through) END AS activityThrough
      FROM sessions s LEFT JOIN transcript t USING (host) GROUP BY target`
    )
    .all({ kind, targets: JSON.stringify(targets), from, to });
}

/** Work per target in [from, to), in the order `readWork` returns it, or undefined when the
 * prepared sums belong to another generation. */
export function targetWork(
  db: Database,
  generation: string,
  kind: TargetKind,
  targets: readonly string[],
  from: number,
  to: number
): Work[] | undefined {
  const stamp = db
    .query<{ generation_id: string }, []>("SELECT generation_id FROM timeline_work_generation")
    .get();
  if (stamp?.generation_id !== generation) return undefined;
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
  // A project or all projects ties most sessions, so start from the hour's rows; a list of issues
  // or experiments ties few, so start from their ties.
  const columns = `t.target, w.state, w.classifier_tag, w.slope, w.edges, w.hour,
      max(?1, t.from_at) AS lo, min(?2, t.to_at) AS hi`;
  const edge = db.query<
    HourPart & { target: string; hour: number; lo: number; hi: number },
    [number, number, number, string, string]
  >(
    kind === "all" || kind === "project"
      ? `SELECT ${columns} FROM work_hours w CROSS JOIN timeline_ties t
        ON t.kind = ?4 AND t.host = w.host AND t.session_id = w.session_id
        WHERE w.hour = ?3 AND t.target = ?5 ->> '$[0]' AND t.to_at > ?1 AND t.from_at < ?2`
      : `SELECT ${columns} FROM json_each(?5) k CROSS JOIN timeline_ties t
          ON t.kind = ?4 AND t.target = k.value AND t.to_at > ?1 AND t.from_at < ?2
        CROSS JOIN work_hours w ON w.host = t.host AND w.session_id = t.session_id AND w.hour = ?3`
  );
  if ((kind === "all" || kind === "project") && targets.length !== 1)
    throw new Error("A project or all-project read names one target.");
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
