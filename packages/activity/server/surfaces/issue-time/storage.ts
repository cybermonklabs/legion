import type { Database } from "bun:sqlite";
import { z } from "zod";
import { issueKeySchema } from "../../../shared/contract";
import type { Migration, RefreshStep } from "../../model";
import { belongingPeriods } from "../../model/session-spans";
import { readWork, workHourMs } from "../../model/work-sums";
import type { StoreReader } from "../../sources/store";

export const documentedHorizon = Date.parse("2026-12-15T00:00:00Z");
const splitSql = `SELECT host, session_id, day, attribution, issue_key, issues, working_s, waiting_s, missing_s
  FROM events.session_issue_time(
    since = fromUnixTimestamp64Milli({from:Int64}, 'UTC'),
    until = fromUnixTimestamp64Milli({to:Int64}, 'UTC'),
    issues = '%'
  )`;
const splitSchema = z
  .strictObject({
    host: z.string(),
    session_id: z.string(),
    day: z.iso.date(),
    attribution: z.enum(["visit", "claim", "shared", "inherited", "unattributed"]),
    issue_key: z.union([issueKeySchema, z.literal("")]),
    issues: z.array(issueKeySchema),
    working_s: z.number().nonnegative(),
    waiting_s: z.number().nonnegative(),
    missing_s: z.number().nonnegative(),
  })
  .refine(
    ({ attribution, issue_key }) =>
      attribution === "inherited" ||
      (issue_key === "") === ["shared", "unattributed"].includes(attribution)
  );
type Split = z.infer<typeof splitSchema>;

const coverageSql = `SELECT toUnixTimestamp64Milli(horizon) AS horizon,
    toUnixTimestamp64Milli(marker_through) AS marker_through,
    toUnixTimestamp64Milli(refreshed_at) AS refreshed_at,
    toUnixTimestamp64Milli(first_complete_from) AS first_complete_from,
    initial_fill_pending, pending_sessions
  FROM events.session_issue_time_coverage`;
const integer = z
  .union([z.number(), z.string().regex(/^\d+$/).transform(Number)])
  .pipe(z.int().nonnegative());
export const sourceCoverageSchema = z.strictObject({
  horizon: integer,
  marker_through: integer.nullable(),
  refreshed_at: integer.nullable(),
  first_complete_from: integer.nullable(),
  initial_fill_pending: integer.nullable(),
  pending_sessions: integer,
});
export type SourceCoverage = z.infer<typeof sourceCoverageSchema>;

export const migrations: readonly Migration[] = [
  {
    id: "issue-time.001",
    sql: `
      CREATE TABLE issue_time_generation (
        generation_id TEXT PRIMARY KEY, source_coverage TEXT
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE issue_time_windows (
        from_at INTEGER PRIMARY KEY, to_at INTEGER NOT NULL, source_error INTEGER NOT NULL
      ) STRICT;
      CREATE TABLE issue_time_members (
        from_at INTEGER NOT NULL, issue_key TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
        PRIMARY KEY (from_at, issue_key, host, session_id)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE issue_time_sessions (
        from_at INTEGER NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL, state TEXT NOT NULL,
        PRIMARY KEY (from_at, host, session_id)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE issue_time_parts (
        from_at INTEGER NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
        attribution TEXT NOT NULL, issue_key TEXT NOT NULL, issues TEXT NOT NULL,
        classified_ms INTEGER NOT NULL, outside_ms INTEGER NOT NULL,
        PRIMARY KEY (from_at, host, session_id, attribution, issue_key, issues)
      ) WITHOUT ROWID, STRICT;
    `,
  },
];

const classifiedStates: Record<string, true> = {
  model: true,
  tool_work: true,
  stalled: true,
  interrupted: true,
  poll_loop: true,
  message_wait: true,
  parked: true,
};
const classifiedMs = (row: Split) =>
  Math.round(row.working_s * 1000) + Math.round(row.waiting_s * 1000);

type Window = { from: number; to: number };
type PreparedWindow = Window & { split: Map<string, Split[]> | null };

async function readCoverage(store: StoreReader, signal: AbortSignal) {
  try {
    let coverage: SourceCoverage | null = null;
    for await (const row of store(coverageSql, {}, sourceCoverageSchema.parse, signal)) {
      if (coverage !== null) return null;
      coverage = row;
    }
    return coverage;
  } catch {
    signal.throwIfAborted();
    return null;
  }
}

async function readSplit(store: StoreReader, window: Window, signal: AbortSignal) {
  try {
    const sessions = new Map<string, Split[]>();
    for await (const row of store(splitSql, window, splitSchema.parse, signal)) {
      const key = JSON.stringify([row.host, row.session_id]);
      const rows = sessions.get(key);
      if (rows === undefined) sessions.set(key, [row]);
      else rows.push(row);
    }
    return sessions;
  } catch {
    signal.throwIfAborted();
    return null;
  }
}

const memberPeriods = belongingPeriods("SELECT * FROM memberships", "issue");

function publishWindow(db: Database, generation: string, { from, to, split }: PreparedWindow) {
  db.run("INSERT INTO issue_time_windows VALUES (?, ?, ?)", [from, to, split === null ? 1 : 0]);
  db.query<unknown, { from: number; to: number }>(
    `INSERT OR IGNORE INTO issue_time_members
      SELECT $from, issue_key, host, session_id FROM (${memberPeriods})
      WHERE from_at < $to AND to_at > $from
      UNION ALL
      SELECT $from, issue_key, host, session_id FROM memberships m
      WHERE started_at < $to AND (ended_at IS NULL OR ended_at > $from)
        AND NOT EXISTS (SELECT 1 FROM session_spans s WHERE (s.host, s.session_id) = (m.host, m.session_id))`
  ).run({ from, to });
  if (split === null) return;

  const expected = new Map<string, { classified: number; outside: number }>();
  for (const { rowKey, state, ms } of readWork(
    db,
    `WITH generation AS (
      SELECT $generation AS id, $generation AS work_sums_generation_id
    ), population AS (
      SELECT DISTINCT json_array(host, session_id) AS rowKey, host, session_id,
        NULL AS from_at, NULL AS to_at FROM issue_time_members WHERE from_at = $from
    )`,
    { generation, from, to }
  )) {
    const total = expected.get(rowKey) ?? { classified: 0, outside: 0 };
    if (Object.hasOwn(classifiedStates, state)) total.classified += ms;
    if (state === "outside_classifier" || state === "residual_gap") total.outside += ms;
    expected.set(rowKey, total);
  }

  const members = db.query<
    { host: string; session_id: string; certified: number },
    { from: number; to: number }
  >(`
    SELECT m.host, m.session_id,
      coalesce(c.complete_through >= min($to, s.to_at), 0) AS certified
    FROM (SELECT DISTINCT host, session_id FROM issue_time_members WHERE from_at = $from) m
    LEFT JOIN session_spans s USING (host, session_id)
    LEFT JOIN session_work_coverage c USING (host, session_id)`);
  const insertSession = db.query("INSERT INTO issue_time_sessions VALUES (?, ?, ?, ?)");
  const insertPart = db.query(`INSERT INTO issue_time_parts VALUES (?, ?, ?, ?, ?, ?, ?, ?)
    ON CONFLICT DO UPDATE SET classified_ms = classified_ms + excluded.classified_ms,
      outside_ms = outside_ms + excluded.outside_ms`);
  for (const { host, session_id, certified } of members.iterate({ from, to })) {
    const key = JSON.stringify([host, session_id]);
    const parts = split.get(key) ?? [];
    const { classified, outside } = expected.get(key) ?? { classified: 0, outside: 0 };
    const observed = parts.reduce((sum, row) => sum + classifiedMs(row), 0);
    if (!certified) insertSession.run(from, host, session_id, "pending_certification");
    else if (parts.length === 0 && (classified > 0 || outside > 0))
      insertSession.run(from, host, session_id, "incomplete_split");
    else if (Math.abs(observed - classified) > 1)
      insertSession.run(from, host, session_id, "unreconciled_split");
    else {
      insertSession.run(from, host, session_id, "verified");
      for (const row of parts) {
        const candidates = JSON.stringify([...new Set(row.issues)].sort());
        insertPart.run(
          from,
          host,
          session_id,
          row.attribution,
          row.issue_key,
          candidates,
          classifiedMs(row),
          Math.round(row.missing_s * 1000)
        );
      }
    }
  }
}

/** The publish callback can read the new work sums before the core writer stamps its checkpoint. */
export function refresh(store: StoreReader): readonly RefreshStep[] {
  return [
    {
      async prepare(cut, signal) {
        const windows = [24, 168]
          .map((hours) => ({ from: cut.to - hours * workHourMs, to: cut.to }))
          .filter(({ from }) => from >= cut.from);
        const coverage = windows.length === 0 ? null : await readCoverage(store, signal);
        const prepared: PreparedWindow[] = [];
        for (const window of windows) {
          if (window.from >= (coverage?.horizon ?? documentedHorizon)) {
            prepared.push({ ...window, split: await readSplit(store, window, signal) });
          }
        }
        return (db, generation) => {
          db.run("DELETE FROM issue_time_generation");
          db.run("DELETE FROM issue_time_windows");
          db.run("DELETE FROM issue_time_members");
          db.run("DELETE FROM issue_time_sessions");
          db.run("DELETE FROM issue_time_parts");
          db.run("INSERT INTO issue_time_generation VALUES (?, ?)", [
            generation,
            coverage === null ? null : JSON.stringify(coverage),
          ]);
          for (const window of prepared) publishWindow(db, generation, window);
          return undefined;
        };
      },
    },
  ];
}
