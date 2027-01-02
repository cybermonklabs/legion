import type { Database } from "bun:sqlite";
import { z } from "zod";
import type { Migration, RefreshStep, SurfaceStepContext, WriteGeneration } from "../../model";
import { unlisted } from "../../model/unlisted";
import type { StoreReader } from "../../sources/store";
import type { ReadCut, SessionKey } from "../../sources/types";

/**
 * The surface whose preparation keeps the store's session split of the experiment members. It is
 * a surface of its own, so its failure never drops the tool time and model cost read.
 */
export const experimentIssueTimeSurface = "experiment-issue-time";

/**
 * The comparison's issue contributions read the store's split of each member session's time by
 * issue, by UTC hour (`events.session_issue_time`). `experiment_issue_time_sessions` names each
 * member session whose split was read, and the hours read, [`read_from`, `read_to`);
 * `experiment_issue_time` holds each split row of those hours, its `issues` a JSON array;
 * `experiment_issue_time_read` holds the generation and observation of the last kept read.
 */
export const experimentIssueTimeMigrations: readonly Migration[] = [
  {
    id: "experiment.021",
    sql: `
      CREATE TABLE experiment_issue_time_sessions (
        host TEXT NOT NULL, session_id TEXT NOT NULL,
        read_from INTEGER NOT NULL, read_to INTEGER NOT NULL CHECK (read_to >= read_from),
        PRIMARY KEY (host, session_id)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE experiment_issue_time (
        host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL,
        issue_key TEXT NOT NULL, attribution TEXT NOT NULL, issues TEXT NOT NULL,
        ms INTEGER NOT NULL CHECK (ms >= 0),
        PRIMARY KEY (host, session_id, hour, issue_key, attribution, issues)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE experiment_issue_time_read (
        singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
        generation_id TEXT NOT NULL, observed_at INTEGER NOT NULL
      ) STRICT;
    `,
  },
];

const hourMs = 3_600_000;
const executionSeconds = 60;
/** Member sessions named in one store read of the split. */
export const issueReadKeys = 512;
/**
 * Hours in one store read of the split, each a call of the view (`issueHoursSql`). The calls of
 * one statement run together: on a local copy of the view, 24 of them over a busy day's rows took
 * 547 MB, a third of the reader's `max_memory_usage`, so a statement takes half that.
 */
export const issueReadHours = 12;
const fillReserveMs = 20_000;

/**
 * The split's coverage receipt. Only hours before `markerThrough` are split for good, and none
 * before the first fill is proven done (`completeFrom`); the view refuses a stale count.
 */
export const issueCoverageSql = `/* experiment:issue-time:coverage */
  SELECT toUnixTimestamp64Milli(marker_through) AS markerThrough,
    toUnixTimestamp64Milli(first_complete_from) AS completeFrom
  FROM events.session_issue_time_coverage`;

const listedMembers = unlisted(
  "members",
  "SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]') FROM json_each(?2)",
  ["s.host", "s.session_id"]
);

/** Drops the kept sessions read only before ?1, and those not in the member list ?2: a JSON
 * array of `[host, session]` pairs. */
export const dropStaleSessionsSql = `WITH ${listedMembers.ctes}
  DELETE FROM experiment_issue_time_sessions AS s WHERE s.read_to < ?1 OR ${listedMembers.test}`;

/**
 * The split rows of the given sessions in each of `hours`, each hour a call of the view: its
 * parameters are constants, so one call cannot answer by hour. The session filter reaches the
 * stored rows' primary key, so a call reads the named sessions' rows of one day, whatever else the
 * store holds. The store sends an answer only when the whole statement ended (`wait_end_of_query`)
 * and with its row count, so an hour that answered no row holds no split.
 */
export function issueHoursSql(hours: readonly number[]): string {
  const calls = hours.map(
    (hour) => `SELECT toString(host) AS host, session_id AS sessionId, toInt64(${hour}) AS hour,
      issue_key AS issueKey, attribution, issues,
      toInt64(round(working_s * 1000)) + toInt64(round(waiting_s * 1000)) + toInt64(round(missing_s * 1000)) AS ms
    FROM events.session_issue_time(issues = '%',
      since = fromUnixTimestamp64Milli(${hour}, 'UTC'), until = fromUnixTimestamp64Milli(${hour + hourMs}, 'UTC'))
    WHERE (host, session_id) IN (SELECT arrayJoin(arrayZip({hosts:Array(String)}, {sessions:Array(String)})))`
  );
  return `/* experiment:issue-time:hours */\n${calls.join("\nUNION ALL\n")}`;
}

const integer = z
  .union([
    z.number(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number),
  ])
  .pipe(z.int());
const coverageRow = z.object({
  markerThrough: integer.nullable(),
  completeFrom: integer.nullable(),
});
const splitRow = z.object({
  host: z.string().min(1),
  sessionId: z.string().min(1),
  hour: integer,
  issueKey: z.string(),
  attribution: z.string().min(1),
  issues: z.array(z.string()),
  ms: integer.pipe(z.int().nonnegative()),
});
type SplitRow = z.output<typeof splitRow>;

function decoder<S extends z.ZodType>(name: string, schema: S) {
  return (raw: unknown): z.output<S> => {
    const parsed = schema.safeParse(raw);
    if (!parsed.success)
      throw new Error(`The activity store returned an invalid Experiment ${name} row.`);
    return parsed.data;
  };
}

const keyOf = (host: string, sessionId: string) => `${host}\u0000${sessionId}`;

function keptRead(db: Database, last: SurfaceStepContext["last"], observedAt: number) {
  if (last?.generation == null || last.observedAt === null) return false;
  const row = db
    .query<{ generation: string; observedAt: number }, []>(
      "SELECT generation_id AS generation, observed_at AS observedAt FROM experiment_issue_time_read"
    )
    .get();
  return (
    row?.generation === last.generation &&
    row.observedAt === last.observedAt &&
    row.observedAt <= observedAt
  );
}

async function readCoverage(store: StoreReader, signal: AbortSignal) {
  const rows: z.output<typeof coverageRow>[] = [];
  for await (const row of store(
    issueCoverageSql,
    {},
    decoder("issue-time coverage", coverageRow),
    signal,
    executionSeconds
  ))
    rows.push(row);
  const [row] = rows;
  if (row === undefined || rows.length > 1)
    throw new Error("The activity store returned no single issue-time coverage row.");
  return row;
}

async function readSplit(
  store: StoreReader,
  keys: readonly SessionKey[],
  hours: readonly number[],
  signal: AbortSignal
) {
  const asked = new Set(keys.map(({ host, sessionId }) => keyOf(host, sessionId)));
  const rows: SplitRow[] = [];
  for await (const row of store(
    issueHoursSql(hours),
    { hosts: keys.map(({ host }) => host), sessions: keys.map(({ sessionId }) => sessionId) },
    decoder("issue time", splitRow),
    signal,
    executionSeconds
  )) {
    if (!asked.has(keyOf(row.host, row.sessionId)) || !hours.includes(row.hour))
      throw new Error("The activity store returned an invalid Experiment issue time row.");
    rows.push(row);
  }
  return rows;
}

/**
 * The refresh step of the split read. It reads only experiment member sessions, named by the
 * memberships of the last published generation, and of each only the hours its kept read lacks:
 * the window's hours on its first read, then the hours settled since. An hour is settled when it
 * ends by the cut and by the split's marker (`issueCoverageSql`); a later change to a settled
 * hour's split is not read again. Sessions are read `issueReadKeys` and hours `issueReadHours` at
 * a time, the sessions with the fewest hours to read first, until `fillReserveMs` before the
 * budget ends; a session keeps the hours it was read through, so a later refresh reads on from
 * there. Without a kept read of its own, or with one observed after this cut, everything is read
 * again. A read that fails or ends short fails the step: the core keeps the last write.
 */
export function experimentIssueTimeRefresh(store: StoreReader): RefreshStep {
  return {
    surface: experimentIssueTimeSurface,
    async prepare(cut: ReadCut, signal, { db, last, budgetEndsAt }): Promise<WriteGeneration> {
      const observedAt = cut.observedAt;
      if (observedAt === undefined || !Number.isSafeInteger(observedAt))
        throw new Error("The Experiment issue time read needs the cut's observation time.");
      const windowStart = Math.floor(cut.from / hourMs) * hourMs;
      const members = db
        .query<SessionKey, []>(
          "SELECT DISTINCT host, session_id AS sessionId FROM experiment_memberships ORDER BY host, session_id"
        )
        .all();
      const kept = keptRead(db, last, observedAt);
      const census = new Map(
        (kept
          ? db
              .query<SessionKey & { readFrom: number; readTo: number }, []>(
                `SELECT host, session_id AS sessionId, read_from AS readFrom, read_to AS readTo
                 FROM experiment_issue_time_sessions WHERE read_to >= ${windowStart}`
              )
              .all()
          : []
        ).map((row) => [keyOf(row.host, row.sessionId), row])
      );
      const { markerThrough, completeFrom } =
        members.length === 0
          ? { markerThrough: null, completeFrom: null }
          : await readCoverage(store, signal);
      const settled =
        markerThrough === null || completeFrom === null
          ? null
          : Math.floor(Math.min(cut.to, markerThrough) / hourMs) * hourMs;
      const firstHour = Math.max(windowStart, Math.ceil((completeFrom ?? 0) / hourMs) * hourMs);
      const byStart = new Map<number, SessionKey[]>();
      for (const member of members) {
        const start = census.get(keyOf(member.host, member.sessionId))?.readTo ?? firstHour;
        if (settled === null || start >= settled) continue;
        const group = byStart.get(start) ?? [];
        group.push(member);
        byStart.set(start, group);
      }
      const readTo = new Map<string, { key: SessionKey; from: number; to: number }>();
      const rows: SplitRow[] = [];
      reading: for (const [start, keys] of [...byStart].sort(([a], [b]) => b - a))
        for (
          let from = start;
          settled !== null && from < settled;
          from += issueReadHours * hourMs
        ) {
          const hours = Array.from(
            { length: Math.min(issueReadHours, (settled - from) / hourMs) },
            (_, i) => from + i * hourMs
          );
          for (let first = 0; first < keys.length; first += issueReadKeys) {
            if (Date.now() >= budgetEndsAt - fillReserveMs) break reading;
            const batch = keys.slice(first, first + issueReadKeys);
            for (const row of await readSplit(store, batch, hours, signal)) rows.push(row);
            const to = from + hours.length * hourMs;
            for (const key of batch) {
              const id = keyOf(key.host, key.sessionId);
              readTo.set(id, { key, from: census.get(id)?.readFrom ?? start, to });
            }
          }
        }
      const memberList = JSON.stringify(members.map(({ host, sessionId }) => [host, sessionId]));
      return (writer, generation) => {
        if (!kept) {
          writer.run("DELETE FROM experiment_issue_time_sessions");
          writer.run("DELETE FROM experiment_issue_time");
        }
        writer.run(dropStaleSessionsSql, [windowStart, memberList]);
        writer.run(
          "UPDATE experiment_issue_time_sessions SET read_from = max(read_from, ?) WHERE read_from < ?",
          [windowStart, windowStart]
        );
        writer.run(
          `DELETE FROM experiment_issue_time AS t WHERE hour < ? OR NOT EXISTS (
            SELECT 1 FROM experiment_issue_time_sessions s
            WHERE s.host = t.host AND s.session_id = t.session_id
          )`,
          [windowStart]
        );
        const session = writer.query(
          `INSERT INTO experiment_issue_time_sessions (host, session_id, read_from, read_to)
           VALUES (?1, ?2, ?3, ?4)
           ON CONFLICT (host, session_id) DO UPDATE SET read_from = ?3, read_to = ?4`
        );
        for (const { key, from, to } of readTo.values())
          session.run(key.host, key.sessionId, Math.max(from, windowStart), to);
        // The view groups by project too; two rows that differ only there are the same time.
        const row = writer.query(
          `INSERT INTO experiment_issue_time (host, session_id, hour, issue_key, attribution, issues, ms)
           VALUES (?, ?, ?, ?, ?, ?, ?)
           ON CONFLICT DO UPDATE SET ms = ms + excluded.ms`
        );
        for (const split of rows)
          row.run(
            split.host,
            split.sessionId,
            split.hour,
            split.issueKey,
            split.attribution,
            JSON.stringify(split.issues),
            split.ms
          );
        writer.run(
          `INSERT INTO experiment_issue_time_read (singleton, generation_id, observed_at)
           VALUES (1, ?1, ?2)
           ON CONFLICT (singleton) DO UPDATE SET generation_id = ?1, observed_at = ?2`,
          [generation, observedAt]
        );
        return undefined;
      };
    },
  };
}
