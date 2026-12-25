import type { Database } from "bun:sqlite";
import { z } from "zod";
import { issueKeySchema } from "../../../shared/contract";
import type { OmissionReason } from "../../../shared/issue-time";
import { workTimeParts } from "../../../shared/timeline";
import type { Migration, RefreshStep } from "../../model";
import { belongingPeriods, sessionSpans } from "../../model/session-spans";
import {
  readWork,
  transcriptCoverage,
  verifiedWorkCoverage,
  type Work,
  workHourMs,
  workIncomplete,
} from "../../model/work-sums";
import type { Bindings } from "../../selection";
import { type StoreReader, StoreResponseError } from "../../sources/store";

const splitSql = `SELECT host, session_id, day, attribution, issue_key, issues, working_s, waiting_s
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
  })
  .refine(
    ({ attribution, issue_key }) =>
      attribution === "inherited" ||
      (issue_key === "") === ["shared", "unattributed"].includes(attribution)
  );
type Split = z.infer<typeof splitSchema>;

const daysSql = `SELECT minOrNull(day) AS first_day, maxOrNull(day) AS last_day
  FROM events.session_issue_time_by_day(
    since = fromUnixTimestamp64Milli({from:Int64}, 'UTC'),
    until = fromUnixTimestamp64Milli({to:Int64}, 'UTC')
  )`;
const daysSchema = z
  .strictObject({ first_day: z.iso.date().nullable(), last_day: z.iso.date().nullable() })
  .refine(({ first_day, last_day }) =>
    first_day === null ? last_day === null : last_day !== null && first_day <= last_day
  );
type ObservedDays = z.infer<typeof daysSchema>;

const coverageSql = `SELECT
    toUnixTimestamp64Milli(horizon) AS horizon,
    toUnixTimestamp64Milli(marker_through) AS marker_through,
    toUnixTimestamp64Milli(refreshed_at) AS refreshed_at,
    toUnixTimestamp64Milli(first_complete_from) AS first_complete_from,
    initial_fill_pending,
    pending_sessions,
    toUnixTimestamp64Milli(counted_at) AS counted_at
  FROM events.session_issue_time_coverage LIMIT 2`;
const timestamp = z
  .union([z.number(), z.string().regex(/^\d+$/).transform(Number)])
  .pipe(z.int().nonnegative().max(8_640_000_000_000_000));
const unsignedCount = z
  .union([z.int().nonnegative().transform(String), z.string().regex(/^(0|[1-9]\d{0,19})$/)])
  .refine((value) => value.length < 20 || value <= "18446744073709551615");
export const sourceCoverageSchema = z
  .strictObject({
    horizon: timestamp,
    marker_through: timestamp.nullable(),
    refreshed_at: timestamp.nullable(),
    first_complete_from: timestamp.nullable(),
    initial_fill_pending: unsignedCount.nullable(),
    pending_sessions: unsignedCount,
    counted_at: timestamp,
  })
  .refine(
    ({ horizon, marker_through, refreshed_at, first_complete_from, counted_at }) =>
      horizon <= counted_at &&
      [marker_through, refreshed_at, first_complete_from].every(
        (at) => at === null || (horizon <= at && at <= counted_at)
      ) &&
      (first_complete_from === null ||
        marker_through === null ||
        first_complete_from <= marker_through)
  );
export type SourceCoverage = z.infer<typeof sourceCoverageSchema>;
const coverageMaxAgeMs = 10 * 60_000;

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
  {
    id: "issue-time.002",
    sql: `
      CREATE TABLE issue_time_observed_days (
        generation_id TEXT PRIMARY KEY, first_day TEXT, last_day TEXT, source_error INTEGER NOT NULL
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE issue_time_session_checks (
        from_at INTEGER NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
        state TEXT NOT NULL, outside_ms INTEGER NOT NULL,
        PRIMARY KEY (from_at, host, session_id)
      ) WITHOUT ROWID, STRICT;
    `,
  },
  {
    id: "issue-time.003",
    sql: `CREATE TABLE issue_time_reconciled_generation (
      generation_id TEXT PRIMARY KEY
    ) WITHOUT ROWID, STRICT`,
  },
  {
    id: "issue-time.004",
    sql: `
      CREATE TABLE issue_time_active_generation (
        generation_id TEXT PRIMARY KEY
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE issue_time_active_session_checks (
        from_at INTEGER NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
        state TEXT NOT NULL, waiting_ms INTEGER NOT NULL CHECK (waiting_ms >= 0),
        full_active_ms INTEGER CHECK (full_active_ms >= 0),
        full_waiting_ms INTEGER CHECK (full_waiting_ms >= 0),
        CHECK (state <> 'verified' OR (full_active_ms IS NOT NULL AND full_waiting_ms IS NOT NULL)),
        PRIMARY KEY (from_at, host, session_id)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE issue_time_active_parts (
        from_at INTEGER NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
        attribution TEXT NOT NULL, issue_key TEXT NOT NULL, issues TEXT NOT NULL,
        active_ms INTEGER NOT NULL CHECK (active_ms > 0),
        PRIMARY KEY (from_at, host, session_id, attribution, issue_key, issues)
      ) WITHOUT ROWID, STRICT;
    `,
  },
];

type Window = { from: number; to: number };
type PreparedWindow = Window & { split: Map<string, Split[]> | null };
type WorkingBucket = {
  attribution: "direct" | "inherited" | "shared" | "unattributed";
  issue: string;
  candidates: string;
  workingMs: number;
};

function logSourceError(source: "split" | "stored days" | "coverage", cause: unknown) {
  const reason =
    cause instanceof z.ZodError
      ? "invalid row"
      : cause instanceof StoreResponseError
        ? `HTTP ${cause.status}${cause.clickHouseCode === undefined ? "" : `, store code ${cause.clickHouseCode}`}`
        : "read error";
  console.warn(`Activity could not read issue time ${source} (${reason}).`);
}

async function readStoreCoverage(store: StoreReader, signal: AbortSignal) {
  try {
    let coverage: SourceCoverage | undefined;
    for await (const row of store(coverageSql, {}, sourceCoverageSchema.parse, signal)) {
      if (coverage !== undefined) return null;
      coverage = row;
    }
    if (coverage === undefined || Math.abs(Date.now() - coverage.counted_at) > coverageMaxAgeMs)
      return null;
    return coverage;
  } catch (cause) {
    signal.throwIfAborted();
    logSourceError("coverage", cause);
    return null;
  }
}

async function readObservedDays(store: StoreReader, { from, to }: Window, signal: AbortSignal) {
  try {
    let days: ObservedDays | undefined;
    for await (const row of store(daysSql, { from, to }, daysSchema.parse, signal)) {
      if (days !== undefined) throw new Error("Expected one issue time day summary.");
      days = row;
    }
    return days ?? { first_day: null, last_day: null };
  } catch (cause) {
    signal.throwIfAborted();
    logSourceError("stored days", cause);
    return null;
  }
}

async function readSplit(store: StoreReader, window: Window, signal: AbortSignal) {
  const sessions = new Map<string, Split[]>();
  for await (const row of store(splitSql, window, splitSchema.parse, signal)) {
    const key = JSON.stringify([row.host, row.session_id]);
    const rows = sessions.get(key);
    if (rows === undefined) sessions.set(key, [row]);
    else rows.push(row);
  }
  return sessions;
}

export function readSessionWork(db: Database, population: string, bindings: Bindings) {
  const sessions = new Map<string, Work[]>();
  for (const row of readWork(db, `WITH population AS (${population})`, bindings)) {
    const rows = sessions.get(row.rowKey);
    if (rows === undefined) sessions.set(row.rowKey, [row]);
    else rows.push(row);
  }
  return sessions;
}

// Runs inside the publish of `generation`, after the core stamps its session spans with it.
function publishWindow(db: Database, generation: string, { from, to, split }: PreparedWindow) {
  db.run("INSERT INTO issue_time_windows VALUES (?, ?, ?)", [from, to, split === null ? 1 : 0]);
  db.query<unknown, { from: number; to: number }>(
    `INSERT OR IGNORE INTO issue_time_members
      SELECT $from, issue_key, host, session_id
      FROM (${belongingPeriods(db, generation, "SELECT * FROM memberships", "issue")})
      WHERE from_at < $to AND to_at > $from`
  ).run({ from, to });
  if (split === null) return;

  const expected = readSessionWork(
    db,
    `SELECT DISTINCT json_array(host, session_id) AS rowKey, host, session_id,
      NULL AS from_at, NULL AS to_at FROM issue_time_members WHERE from_at = $from`,
    { from, to }
  );

  const members = db.query<
    { host: string; session_id: string; certified: number },
    { from: number; to: number }
  >(`
    WITH ${transcriptCoverage}, ${verifiedWorkCoverage}
    SELECT m.host, m.session_id,
      NOT (h.transcript_through IS NULL OR (${workIncomplete})) AS certified
    FROM (SELECT DISTINCT host, session_id FROM issue_time_members WHERE from_at = $from) m
    LEFT JOIN verified_work_coverage w USING (host, session_id)
    LEFT JOIN ${sessionSpans(db, generation)} s USING (host, session_id)
    LEFT JOIN transcript_coverage h USING (host)`);
  const insertSession = db.query<
    unknown,
    [number, string, string, OmissionReason | "verified", number, number | null, number | null]
  >("INSERT INTO issue_time_active_session_checks VALUES (?, ?, ?, ?, ?, ?, ?)");
  const insertPart = db.query("INSERT INTO issue_time_active_parts VALUES (?, ?, ?, ?, ?, ?, ?)");
  for (const { host, session_id, certified } of members.iterate({ from, to })) {
    const key = JSON.stringify([host, session_id]);
    const splitRows = split.get(key) ?? [];
    const clock = workTimeParts(expected.get(key) ?? []);
    const activeMs = clock?.work ?? 0;
    const stalledOrInterruptedMs = (clock?.stalled ?? 0) + (clock?.interrupted ?? 0);
    const expectedWaiting = clock?.waiting ?? 0;
    let workingMs = 0;
    let waitingMs = 0;
    const buckets = new Map<string, WorkingBucket>();
    for (const row of splitRows) {
      const work = Math.round(row.working_s * 1000);
      workingMs += work;
      waitingMs += Math.round(row.waiting_s * 1000);
      if (work === 0) continue;
      const attribution =
        row.attribution === "visit" || row.attribution === "claim" ? "direct" : row.attribution;
      const candidates = JSON.stringify([...new Set(row.issues)].sort());
      const bucketKey = JSON.stringify([attribution, row.issue_key, candidates]);
      const bucket = buckets.get(bucketKey);
      if (bucket === undefined)
        buckets.set(bucketKey, { attribution, issue: row.issue_key, candidates, workingMs: work });
      else bucket.workingMs += work;
    }
    let omission: OmissionReason | undefined;
    if (!certified) omission = "pending_certification";
    else if (clock !== null && clock.unknown > 0) omission = "unsupported_classifier";
    else if (splitRows.length === 0) omission = "incomplete_split";
    else if (
      Math.abs(workingMs - activeMs - stalledOrInterruptedMs) > 1 ||
      Math.abs(waitingMs - expectedWaiting) > 1
    )
      omission = "unreconciled_split";
    else if (activeMs > 0 && buckets.size === 0) omission = "unreconciled_split";
    else if (activeMs > 0 && stalledOrInterruptedMs > 0 && buckets.size > 1)
      omission = "ambiguous_split";
    insertSession.run(
      from,
      host,
      session_id,
      omission ?? "verified",
      omission === undefined ? waitingMs : 0,
      omission === undefined ? activeMs : null,
      omission === undefined ? expectedWaiting : null
    );
    if (omission !== undefined || activeMs === 0) continue;
    for (const bucket of buckets.values()) {
      insertPart.run(
        from,
        host,
        session_id,
        bucket.attribution,
        bucket.issue,
        bucket.candidates,
        stalledOrInterruptedMs === 0 ? bucket.workingMs : activeMs
      );
    }
  }
}

/** The surface name of the issue-time refresh step. */
export const issueTimeSurface = "issue-time";

export function refresh(store: StoreReader): readonly RefreshStep[] {
  return [
    {
      surface: issueTimeSurface,
      async prepare(cut, signal) {
        const windows = [24, 168]
          .map((hours) => ({ from: cut.to - hours * workHourMs, to: cut.to }))
          .filter(({ from }) => from >= cut.from);
        const coverage = await readStoreCoverage(store, signal);
        const dayFrom = Math.max(cut.from, coverage?.horizon ?? cut.from);
        const days =
          dayFrom < cut.to
            ? await readObservedDays(store, { from: dayFrom, to: cut.to }, signal)
            : { first_day: null, last_day: null };
        const retainedFrom =
          coverage?.horizon ?? (days?.first_day == null ? null : Date.parse(days.first_day));
        const prepared: PreparedWindow[] = [];
        let splitReadFailed = false;
        for (const window of windows) {
          if (retainedFrom !== null && window.from < retainedFrom) continue;
          try {
            prepared.push({ ...window, split: await readSplit(store, window, signal) });
          } catch (cause) {
            signal.throwIfAborted();
            if (!splitReadFailed) logSourceError("split", cause);
            splitReadFailed = true;
            prepared.push({ ...window, split: null });
          }
        }
        return (db, generation) => {
          db.run("DELETE FROM issue_time_generation");
          db.run("DELETE FROM issue_time_active_generation");
          db.run("DELETE FROM issue_time_observed_days");
          db.run("DELETE FROM issue_time_windows");
          db.run("DELETE FROM issue_time_members");
          db.run("DELETE FROM issue_time_active_session_checks");
          db.run("DELETE FROM issue_time_active_parts");
          db.run("INSERT INTO issue_time_observed_days VALUES (?, ?, ?, ?)", [
            generation,
            days?.first_day ?? null,
            days?.last_day ?? null,
            days === null ? 1 : 0,
          ]);
          if (coverage !== null)
            db.run("INSERT INTO issue_time_generation VALUES (?, ?)", [
              generation,
              JSON.stringify(coverage),
            ]);
          for (const window of prepared) publishWindow(db, generation, window);
          db.run("INSERT INTO issue_time_active_generation VALUES (?)", [generation]);
          return undefined;
        };
      },
    },
  ];
}
