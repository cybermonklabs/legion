import type {
  Migration,
  PartialWrite,
  RefreshStep,
  SurfaceStepContext,
  WriteGeneration,
} from "../../model";
import type { ReadCut } from "../../sources/types";
import { preparedDensityMigrationSql, publishIssueDensity } from "./prepared-density";
import {
  prepareTargetPart,
  publishTargetRanks,
  stampTargets,
  type TargetPart,
  writeTargetPart,
} from "./target-work";

export const migrations: readonly Migration[] = [
  {
    id: "timeline.001",
    sql: `
      CREATE TABLE IF NOT EXISTS issue_ranks (
        issue_key TEXT PRIMARY KEY, activity_rank INTEGER NOT NULL, session_rank INTEGER NOT NULL
      ) STRICT;
      CREATE INDEX IF NOT EXISTS issue_rank_order ON issue_ranks (activity_rank, session_rank, issue_key);
      INSERT OR IGNORE INTO issue_ranks SELECT issue_key, 0, 0 FROM issues;
    `,
  },
  {
    id: "timeline.002",
    sql: `
      ${preparedDensityMigrationSql}
      CREATE INDEX timeline_markers_issue_at_kind ON markers (issue_key, at, kind);
      CREATE INDEX timeline_memberships_issue_session_window ON memberships
        (issue_key, host, session_id, started_at, ended_at);
    `,
  },
  {
    id: "timeline.003",
    sql: `
      CREATE TABLE timeline_work_windows (
        from_at INTEGER PRIMARY KEY, to_at INTEGER NOT NULL, generation_id TEXT NOT NULL
      ) STRICT;
      CREATE TABLE timeline_prepared_work (
        from_at INTEGER NOT NULL, target TEXT NOT NULL, row_key TEXT NOT NULL,
        state TEXT NOT NULL, classifier_tag TEXT NOT NULL, ms INTEGER NOT NULL,
        PRIMARY KEY (from_at, target, row_key, state, classifier_tag)
      ) WITHOUT ROWID, STRICT;
    `,
  },
  {
    id: "timeline.004",
    sql: `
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
    `,
  },
  {
    // Rows that an earlier writer prepared put sessions in windows by their stored membership
    // span, so the reader must not use them before this writer publishes.
    id: "timeline.005",
    sql: `
      DROP TABLE timeline_target_members;
      DROP TABLE timeline_ties;
      DROP INDEX timeline_memberships_issue_session_window;
      CREATE TABLE timeline_ties (
        kind TEXT NOT NULL, target TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
        from_at INTEGER NOT NULL, to_at INTEGER NOT NULL CHECK (to_at > from_at), work_to INTEGER,
        PRIMARY KEY (kind, target, host, session_id, from_at)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX timeline_ties_session ON timeline_ties (kind, host, session_id);
      DELETE FROM timeline_target_hours;
      DELETE FROM timeline_work_generation;
      DELETE FROM timeline_issue_density;
      DELETE FROM timeline_density_windows;
    `,
  },
  {
    // Each issue's and experiment's active effort in the last day and the last 7 days, so a page
    // of a rolling window ranks its rows without reading every target's work.
    id: "timeline.006",
    sql: `
      CREATE TABLE timeline_target_ranks (
        from_at INTEGER NOT NULL, to_at INTEGER NOT NULL, kind TEXT NOT NULL, target TEXT NOT NULL,
        work_ms INTEGER NOT NULL,
        PRIMARY KEY (from_at, to_at, kind, target)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE timeline_rank_windows (
        from_at INTEGER NOT NULL, to_at INTEGER NOT NULL, generation_id TEXT NOT NULL,
        PRIMARY KEY (from_at, to_at)
      ) WITHOUT ROWID, STRICT;
    `,
  },
  {
    id: "issue-time.005",
    sql: `
      DROP TABLE IF EXISTS issue_time_generation;
      DROP TABLE IF EXISTS issue_time_windows;
      DROP TABLE IF EXISTS issue_time_members;
      DROP TABLE IF EXISTS issue_time_sessions;
      DROP TABLE IF EXISTS issue_time_parts;
      DROP TABLE IF EXISTS issue_time_observed_days;
      DROP TABLE IF EXISTS issue_time_session_checks;
      DROP TABLE IF EXISTS issue_time_reconciled_generation;
      DROP TABLE IF EXISTS issue_time_active_generation;
      DROP TABLE IF EXISTS issue_time_active_session_checks;
      DROP TABLE IF EXISTS issue_time_active_parts;
    `,
  },
  {
    // Nothing has read the issue ranks since Timeline rows are ordered by effort. The work stamp
    // says from when the prepared rows cover the window (NULL: all of it), and the cost of the
    // last newest part plans the next refresh's part.
    id: "timeline.007",
    sql: `
      DROP TABLE issue_ranks;
      ALTER TABLE timeline_work_generation ADD COLUMN complete_from INTEGER;
      CREATE TABLE timeline_write_cost (
        singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
        population_ms REAL NOT NULL, ms_per_hour REAL NOT NULL
      ) STRICT;
    `,
  },
  {
    id: "timeline.008",
    sql: `
      CREATE TABLE timeline_role_ranks (
        from_at INTEGER NOT NULL, to_at INTEGER NOT NULL, experiment_id TEXT NOT NULL,
        role TEXT NOT NULL, work_ms INTEGER NOT NULL,
        PRIMARY KEY (from_at, to_at, experiment_id, role)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE timeline_role_rank_windows (
        from_at INTEGER NOT NULL, to_at INTEGER NOT NULL, generation_id TEXT NOT NULL,
        PRIMARY KEY (from_at, to_at)
      ) WITHOUT ROWID, STRICT;
    `,
  },
];

/** The Timeline step's surface name. A read uses the step's prepared periods, sums, rankings and
 * bucket counts only when they belong to the receipt's generation and cover its window, and
 * otherwise computes from the current core tables. */
export const timelineSurface = "timeline";

const hourMs = 3_600_000;
const dayMs = 86_400_000;
/** The part of the time left that a plan gives the write, so a write up to twice as slow as the
 * last one still fits. */
const planShare = 0.5;
/** Time kept free after the write for the core's own state. */
const marginMs = 5_000;

/**
 * Where the newest part of this refresh's Timeline write starts (a whole hour), or null for the
 * whole window. The write's cost is the last newest part's: a read of every membership and work
 * frontier, plus a cost per hour of the part. After a refresh that did not keep the Timeline,
 * the part is the newest UTC day. With no cost yet, it is the whole window. The history step
 * fills the rest between refreshes.
 */
export function planTimelinePart(
  cut: Pick<ReadCut, "from" | "to">,
  context: Pick<SurfaceStepContext, "db" | "last" | "budgetEndsAt">,
  now = Date.now()
): number | null {
  // The start of the hour the cut ends in, so the smallest part is still one whole hour.
  const lastHour = Math.ceil(cut.to / hourMs) * hourMs - hourMs;
  const part = (from: number) => (from <= cut.from ? null : Math.min(from, lastHour));
  // The start of the day the cut ends in: a cut that ends at midnight takes the day before it.
  if (context.last?.failedAt != null) return part(Math.ceil(cut.to / dayMs) * dayMs - dayMs);
  const cost = context.db
    .query<{ populationMs: number; msPerHour: number }, []>(
      "SELECT population_ms AS populationMs, ms_per_hour AS msPerHour FROM timeline_write_cost"
    )
    .get();
  if (!cost) return null;
  const room = (context.budgetEndsAt - now - marginMs) * planShare - cost.populationMs;
  if (room <= 0) return part(lastHour);
  if (cost.msPerHour <= 0) return null;
  const hours = Math.floor(room / cost.msPerHour);
  return part(Math.ceil((cut.to - hours * hourMs) / hourMs) * hourMs);
}

/** Writes a prepared part and stamps how far the rows now cover, then the rolling windows that
 * this part completes. */
function writePart(
  db: Parameters<WriteGeneration>[0],
  generation: string,
  cut: Pick<ReadCut, "from" | "to">,
  part: TargetPart
) {
  writeTargetPart(db, generation, part);
  stampTargets(db, generation, part.from);
  publishTargetRanks(db, generation, cut.from, cut.to);
  publishIssueDensity(db, generation, cut.from, cut.to);
}

export function refresh(): readonly RefreshStep[] {
  return [
    {
      surface: timelineSurface,
      async prepare(cut, _signal, context): Promise<PartialWrite> {
        const checkpoint = planTimelinePart(cut, context);
        const write: WriteGeneration = (db, generation) => {
          const started = performance.now();
          for (const table of [
            "timeline_ties",
            "timeline_target_hours",
            "timeline_target_ranks",
            "timeline_rank_windows",
            "timeline_role_ranks",
            "timeline_role_rank_windows",
            "timeline_issue_density",
            "timeline_density_windows",
          ])
            db.run(`DELETE FROM ${table}`);
          // The core's new tables are visible only here, in the publish, so the part reads here.
          const part = prepareTargetPart(db, generation, checkpoint, null);
          writePart(db, generation, cut, part);
          const hours = Math.max(1, (cut.to - (checkpoint ?? cut.from)) / hourMs);
          const variableMs = Math.max(0, performance.now() - started - part.populationMs);
          db.run(
            `INSERT INTO timeline_write_cost VALUES (1, ?, ?) ON CONFLICT(singleton) DO UPDATE
            SET population_ms = excluded.population_ms, ms_per_hour = excluded.ms_per_hour`,
            [part.populationMs, variableMs / hours]
          );
          return undefined;
        };
        // The write replaces every part of the last generation, so its checkpoint replaces the
        // stored one; a checkpoint at the window's start is a complete fill.
        return {
          write,
          completeFrom: checkpoint ?? cut.from,
          invalidates: true,
          replacesHistory: true,
        };
      },
      // One UTC day before the checkpoint, read from the published generation; the write joins
      // it to the rows already there.
      async prepareHistory(cut, signal, { db, last }) {
        const stamp = db
          .query<{ generation: string; completeFrom: number | null }, []>(
            "SELECT generation_id AS generation, complete_from AS completeFrom FROM timeline_work_generation"
          )
          .get();
        const to = last?.completeFrom ?? null;
        if (to === null || stamp?.generation !== last?.generation || stamp?.completeFrom !== to)
          return null;
        const from = Math.floor((to - 1) / dayMs) * dayMs;
        const oldest = from <= cut.from;
        signal.throwIfAborted();
        const part = prepareTargetPart(db, stamp.generation, oldest ? null : from, to);
        signal.throwIfAborted();
        const write: WriteGeneration = (writer, generation) => {
          writePart(writer, generation, cut, part);
          return undefined;
        };
        return { write, completeFrom: oldest ? null : from, proof: "committed" as const };
      },
    },
  ];
}
