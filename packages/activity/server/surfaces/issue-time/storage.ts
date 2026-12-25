import type { Database } from "bun:sqlite";
import { z } from "zod";
import { issueKeySchema } from "../../../shared/contract";
import { workTimeParts } from "../../../shared/timeline";
import type { Migration, RefreshStep } from "../../model";
import { belongingPeriods } from "../../model/session-spans";
import { readWork, type Work, workHourMs } from "../../model/work-sums";
import { type StoreReader, StoreResponseError } from "../../sources/store";

const splitSql = `SELECT host, session_id, day, attribution, issue_key, issues, working_s, waiting_s
  FROM events.session_issue_time(
    since = fromUnixTimestamp64Milli({from:Int64}, 'UTC'),
    until = fromUnixTimestamp64Milli({to:Int64}, 'UTC'),
    issues = '%'
  )`;
const splitSchema = z
  .object({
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
];

const classifiedMs = (row: Split) =>
  Math.round(row.working_s * 1000) + Math.round(row.waiting_s * 1000);

type Window = { from: number; to: number };
type PreparedWindow = Window & { split: Map<string, Split[]> | null };

function logSourceError(source: "split" | "stored days", cause: unknown) {
  const reason =
    cause instanceof z.ZodError
      ? "invalid row"
      : cause instanceof StoreResponseError
        ? `HTTP ${cause.status}${cause.clickHouseCode === undefined ? "" : `, store code ${cause.clickHouseCode}`}`
        : "read error";
  console.warn(`Activity could not read issue time ${source} (${reason}).`);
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

const memberPeriods = belongingPeriods("SELECT * FROM memberships", "issue");

function publishWindow(db: Database, { from, to, split }: PreparedWindow) {
  db.run("INSERT INTO issue_time_windows VALUES (?, ?, ?)", [from, to, split === null ? 1 : 0]);
  db.query<unknown, { from: number; to: number }>(
    `INSERT OR IGNORE INTO issue_time_members
      SELECT $from, issue_key, host, session_id FROM (${memberPeriods})
      WHERE from_at < $to AND to_at > $from`
  ).run({ from, to });
  if (split === null) return;

  const expected = new Map<string, Work[]>();
  for (const row of readWork(
    db,
    `WITH population AS (
      SELECT DISTINCT json_array(host, session_id) AS rowKey, host, session_id,
        NULL AS from_at, NULL AS to_at FROM issue_time_members WHERE from_at = $from
    )`,
    { from, to }
  )) {
    const rows = expected.get(row.rowKey);
    if (rows === undefined) expected.set(row.rowKey, [row]);
    else rows.push(row);
  }

  const members = db.query<
    { host: string; session_id: string; certified: number },
    { from: number; to: number }
  >(`
    SELECT m.host, m.session_id,
      coalesce(c.complete_through >= min($to, s.to_at), 0) AS certified
    FROM (SELECT DISTINCT host, session_id FROM issue_time_members WHERE from_at = $from) m
    JOIN session_spans s USING (host, session_id)
    LEFT JOIN session_work_coverage c USING (host, session_id)`);
  const insertSession = db.query("INSERT INTO issue_time_session_checks VALUES (?, ?, ?, ?, ?)");
  const insertPart = db.query(`INSERT INTO issue_time_parts VALUES (?, ?, ?, ?, ?, ?, ?, 0)
    ON CONFLICT DO UPDATE SET classified_ms = classified_ms + excluded.classified_ms`);
  for (const { host, session_id, certified } of members.iterate({ from, to })) {
    const key = JSON.stringify([host, session_id]);
    const splitRows = split.get(key) ?? [];
    const clock = workTimeParts(expected.get(key) ?? []);
    const classified =
      clock === null ? 0 : clock.work + clock.waiting + clock.stalled + clock.interrupted;
    const outside = clock === null ? 0 : clock.outsideClassifier + clock.residualGap;
    const observed = splitRows.reduce((sum, row) => sum + classifiedMs(row), 0);
    if (!certified) insertSession.run(from, host, session_id, "pending_certification", 0);
    else if (clock !== null && clock.unknown > 0)
      insertSession.run(from, host, session_id, "unsupported_classifier", 0);
    else if (splitRows.length === 0)
      insertSession.run(from, host, session_id, "incomplete_split", 0);
    else if (Math.abs(observed - classified) > 1 || (classified === 0 && observed > 0))
      insertSession.run(from, host, session_id, "unreconciled_split", 0);
    else {
      insertSession.run(from, host, session_id, "verified", outside);
      for (const row of splitRows) {
        const candidates = JSON.stringify([...new Set(row.issues)].sort());
        insertPart.run(
          from,
          host,
          session_id,
          row.attribution,
          row.issue_key,
          candidates,
          classifiedMs(row)
        );
      }
    }
  }
}

export function refresh(store: StoreReader): readonly RefreshStep[] {
  return [
    {
      async prepare(cut, signal) {
        const windows = [24, 168]
          .map((hours) => ({ from: cut.to - hours * workHourMs, to: cut.to }))
          .filter(({ from }) => from >= cut.from);
        const days = await readObservedDays(store, cut, signal);
        const firstDay = days?.first_day == null ? null : Date.parse(days.first_day);
        const prepared: PreparedWindow[] = [];
        let splitReadFailed = false;
        for (const window of windows) {
          if (firstDay !== null && window.from < firstDay) continue;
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
          db.run("DELETE FROM issue_time_observed_days");
          db.run("DELETE FROM issue_time_windows");
          db.run("DELETE FROM issue_time_members");
          db.run("DELETE FROM issue_time_session_checks");
          db.run("DELETE FROM issue_time_parts");
          db.run("INSERT INTO issue_time_observed_days VALUES (?, ?, ?, ?)", [
            generation,
            days?.first_day ?? null,
            days?.last_day ?? null,
            days === null ? 1 : 0,
          ]);
          for (const window of prepared) publishWindow(db, window);
          return undefined;
        };
      },
    },
  ];
}
