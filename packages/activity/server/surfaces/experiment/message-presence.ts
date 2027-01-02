import type { Database } from "bun:sqlite";
import { z } from "zod";
import type { Migration, RefreshStep, SurfaceStepContext, WriteGeneration } from "../../model";
import { unlisted } from "../../model/unlisted";
import {
  type CutGuard,
  cutGuard,
  type OpenLoadWait,
  openLoadWait,
  unprovenSessions,
} from "../../sources/cut-guard";
import type { Params, StoreReader } from "../../sources/store";
import type { ReadCut, SessionKey } from "../../sources/types";

/**
 * The surface whose preparation records the last kept read of the experiment members' messages.
 * It is a surface of its own, so its failure never drops the tool time and model cost read.
 */
export const experimentMessageSurface = "experiment-messages";

/**
 * The model of the message read: `experiment_message_sessions` names each member session whose
 * messages were read (the census), from which UTC hour (`read_from`), and whether a committed
 * message of it has no time (`untimed`); `experiment_message_hours` holds each UTC hour in which
 * the store holds a committed message of such a session, of any kind; `experiment_message_read`
 * holds the generation, the observation and the window end (`through`) of the last kept read.
 * `experiment_message_unproven` names each member session whose messages the last read asked for
 * but the cut guard did not prove, with the guard's words (`reason`); such a session is not in the
 * census.
 */
export const experimentMessageMigrations: readonly Migration[] = [
  {
    id: "experiment.009",
    sql: `
      CREATE TABLE experiment_message_sessions (
        host TEXT NOT NULL, session_id TEXT NOT NULL, read_from INTEGER NOT NULL,
        untimed INTEGER NOT NULL CHECK (untimed IN (0, 1)),
        PRIMARY KEY (host, session_id)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE experiment_message_hours (
        host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL,
        PRIMARY KEY (host, session_id, hour)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_message_hours_hour ON experiment_message_hours (hour);
      CREATE TABLE experiment_message_read (
        singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
        generation_id TEXT NOT NULL, observed_at INTEGER NOT NULL, through INTEGER NOT NULL
      ) STRICT;
    `,
  },
  {
    id: "experiment.022",
    sql: `
      CREATE TABLE experiment_message_unproven (
        host TEXT NOT NULL, session_id TEXT NOT NULL, reason TEXT NOT NULL CHECK (reason != ''),
        PRIMARY KEY (host, session_id)
      ) WITHOUT ROWID, STRICT;
    `,
  },
];

const hourMs = 3_600_000;
const executionSeconds = 60;
/** Member sessions named in one store read of their messages. */
export const messageReadKeys = 512;
const fillReserveMs = 20_000;

/**
 * The sessions of `{hosts}` that a batch loaded from `{previous}` to `{observedAt}` changes: each
 * session the batch holds (`events.session_batches`), and each session a reset of it names, other
 * than a reset of usage alone. Their earlier messages can change or disappear, so their history
 * is read again. The reset read takes every row, without FINAL: the memory of FINAL grows with the
 * table, and with no version column FINAL only keeps the last row written for a key, so every row
 * finds each reset that FINAL finds.
 */
export const changedMessageSessionsSql = `/* experiment:messages:changed */
  WITH loaded AS (
    SELECT host, batch FROM transcripts.loads FINAL
    WHERE host IN {hosts:Array(String)}
      AND loaded_at >= fromUnixTimestamp64Milli({previous:Int64}, 'UTC')
      AND loaded_at < fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')
  )
  SELECT DISTINCT toString(host) AS host, session_id AS sessionId FROM (
    SELECT host, session_id FROM events.session_batches
    WHERE host IN {hosts:Array(String)} AND (host, batch) IN (SELECT host, batch FROM loaded)
    UNION ALL
    SELECT host, session_id FROM transcripts.resets
    WHERE host IN {hosts:Array(String)} AND (host, batch) IN (SELECT host, batch FROM loaded)
      AND ifNull(scope, '') != 'usage'
  )
  ORDER BY host, sessionId`;

const keptSessions = unlisted(
  "kept",
  "SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]') FROM json_each(?1)",
  ["s.host", "s.session_id"]
);

/** Drops the read sessions that are not in the list ?1: a JSON array of `[host, session]`
 * pairs. */
export const dropUnkeptSessionsSql = `WITH ${keptSessions.ctes}
  DELETE FROM experiment_message_sessions AS s WHERE ${keptSessions.test}`;

/**
 * Each UTC hour from `{from}` in which the store holds a message of the given sessions, of any
 * kind, from a batch committed before `{observedAt}`; a message with no time gives a row with a
 * null hour. No time bounds it above, so a message whose batch committed before the cut is read
 * whatever its time.
 */
export const messageHoursSql = `/* experiment:messages:hours */
  WITH committed AS (
    SELECT host, batch FROM transcripts.loads FINAL
    WHERE host IN {hosts:Array(String)}
      AND loaded_at < fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')
  )
  SELECT toString(host) AS host, session_id AS sessionId,
    if(isNull(ts), NULL, intDiv(toUnixTimestamp64Milli(assumeNotNull(ts)), ${hourMs}) * ${hourMs}) AS hour
  FROM transcripts.messages
  WHERE (host, session_id) IN (SELECT arrayJoin(arrayZip({hosts:Array(String)}, {sessions:Array(String)})))
    AND (isNull(ts) OR ts >= fromUnixTimestamp64Milli({from:Int64}, 'UTC'))
    AND (host, batch) IN (SELECT host, batch FROM committed)
  GROUP BY host, sessionId, hour
  ORDER BY host, sessionId, hour`;

const changedRow = z.object({ host: z.string().min(1), sessionId: z.string().min(1) });
const hourRow = z.object({
  host: z.string().min(1),
  sessionId: z.string().min(1),
  hour: z
    .union([
      z.number(),
      z
        .string()
        .regex(/^-?\d+$/)
        .transform(Number),
    ])
    .pipe(z.int().refine((value) => value % hourMs === 0))
    .nullable(),
});
type HourRow = z.output<typeof hourRow>;

function decoder<S extends z.ZodType>(name: string, schema: S) {
  return (raw: unknown): z.output<S> => {
    const parsed = schema.safeParse(raw);
    if (!parsed.success)
      throw new Error(`The activity store returned an invalid Experiment ${name} row.`);
    return parsed.data;
  };
}

const keyOf = (host: string, sessionId: string) => `${host}\u0000${sessionId}`;

interface KeptRead {
  generation: string;
  observedAt: number;
}

function keptRead(
  db: Database,
  last: SurfaceStepContext["last"],
  observedAt: number
): KeptRead | null {
  if (last?.generation == null || last.observedAt === null) return null;
  const row = db
    .query<{ generation: string; observedAt: number }, []>(
      "SELECT generation_id AS generation, observed_at AS observedAt FROM experiment_message_read"
    )
    .get();
  return row?.generation === last.generation &&
    row.observedAt === last.observedAt &&
    row.observedAt <= observedAt
    ? row
    : null;
}

async function readChanged(
  store: StoreReader,
  hosts: readonly string[],
  previous: number,
  observedAt: number,
  signal: AbortSignal
) {
  const changed = new Set<string>();
  if (hosts.length === 0 || previous >= observedAt) return changed;
  const params: Params = { hosts, previous, observedAt };
  for await (const row of store(
    changedMessageSessionsSql,
    params,
    decoder("changed message session", changedRow),
    signal,
    executionSeconds
  ))
    changed.add(keyOf(row.host, row.sessionId));
  return changed;
}

async function readHours(
  store: StoreReader,
  keys: readonly SessionKey[],
  from: number,
  observedAt: number,
  signal: AbortSignal
) {
  const asked = new Set(keys.map(({ host, sessionId }) => keyOf(host, sessionId)));
  const rows: HourRow[] = [];
  const params: Params = {
    hosts: keys.map(({ host }) => host),
    sessions: keys.map(({ sessionId }) => sessionId),
    from,
    observedAt,
  };
  for await (const row of store(
    messageHoursSql,
    params,
    decoder("message hour", hourRow),
    signal,
    executionSeconds
  )) {
    if (!asked.has(keyOf(row.host, row.sessionId)) || (row.hour !== null && row.hour < from))
      throw new Error("The activity store returned an invalid Experiment message hour row.");
    rows.push(row);
  }
  return rows;
}

/**
 * The refresh step of the message read. It reads only experiment member sessions, named by the
 * memberships of the last published generation, by key: the store keeps messages sorted by
 * session, so a read by host alone would scan every host's messages.
 *
 * With a kept read of its own, it reads the sessions that the batches loaded since that read's
 * observation change (`changedMessageSessionsSql`), from its own last observation rather than
 * the last generation's, so a failed refresh skips no batch; each changed member's messages are
 * read again from the window's first hour. Without a kept read, or with one observed after this
 * cut, the census starts empty. The changed members first, then the members read from a later
 * hour than the window's first, then the members not yet in the census, are read
 * `messageReadKeys` at a time until `fillReserveMs` before the budget ends. A changed member not
 * read again leaves the census, a member read from a later hour keeps that hour as its start, and
 * a member not read stays out of the census, so each is unknown for the hours its read lacks
 * until a later refresh reads it. A read that fails or ends short fails the step: the core keeps
 * the last write and records why, and `idleModelCostSql` is false while the kept read is not of
 * the current generation.
 *
 * The message read gives a session's messages at the cut only where the cut guard
 * (`server/sources/cut-guard.ts`) proves them: a source not proved complete is not ready, never
 * "no message". Each host has its own guard, checked before the first read of its sessions and
 * again after the last read. A host the guard refuses leaves each of its sessions asked unproven,
 * and a session the store changed after the cut leaves that session alone unproven. An unproven
 * session leaves the census and keeps the guard's words (`messagesUnprovenSql`) until a later
 * refresh reads it. A guard check that finds only open loads waits for them to commit as
 * `openLoadWait` says (`null`: refuse at once).
 */
export function experimentMessageRefresh(
  store: StoreReader,
  { openLoadWait: wait = openLoadWait }: { openLoadWait?: OpenLoadWait | null } = {}
): RefreshStep {
  return {
    surface: experimentMessageSurface,
    async prepare(cut: ReadCut, signal, { db, last, budgetEndsAt }): Promise<WriteGeneration> {
      const observedAt = cut.observedAt;
      if (observedAt === undefined || !Number.isSafeInteger(observedAt))
        throw new Error("The Experiment message read needs the cut's observation time.");
      const windowStart = Math.floor(cut.from / hourMs) * hourMs;
      const members = db
        .query<SessionKey, []>(
          "SELECT DISTINCT host, session_id AS sessionId FROM experiment_memberships ORDER BY host, session_id"
        )
        .all();
      const kept = keptRead(db, last, observedAt);
      const census = new Map<string, number>(
        kept === null
          ? []
          : db
              .query<SessionKey & { readFrom: number }, []>(
                "SELECT host, session_id AS sessionId, read_from AS readFrom FROM experiment_message_sessions"
              )
              .all()
              .map(({ host, sessionId, readFrom }) => [keyOf(host, sessionId), readFrom])
      );
      const current = members.filter(({ host, sessionId }) => census.has(keyOf(host, sessionId)));
      const changed =
        kept === null
          ? new Set<string>()
          : await readChanged(
              store,
              [...new Set(current.map(({ host }) => host))],
              kept.observedAt,
              observedAt,
              signal
            );
      const again = current.filter(({ host, sessionId }) => changed.has(keyOf(host, sessionId)));
      const later = current.filter(({ host, sessionId }) => {
        const key = keyOf(host, sessionId);
        return !changed.has(key) && (census.get(key) ?? windowStart) > windowStart;
      });
      const unread = members.filter(({ host, sessionId }) => !census.has(keyOf(host, sessionId)));
      const queue = [...again, ...later, ...unread];
      const guards = new Map<string, CutGuard>();
      const read: SessionKey[] = [];
      const rows: HourRow[] = [];
      for (let start = 0; start < queue.length; start += messageReadKeys) {
        if (Date.now() >= budgetEndsAt - fillReserveMs) break;
        const keys = queue.slice(start, start + messageReadKeys);
        const refused = new Set<string>();
        for (const [host, own] of Map.groupBy(keys, ({ host }) => host)) {
          const guard =
            guards.get(host) ??
            cutGuard(store, {
              observedAt,
              depends: { messages: true },
              ...(wait === null ? {} : { wait }),
            });
          guards.set(host, guard);
          if (!(await guard.before(own, signal)).proven) refused.add(host);
        }
        // A host refused before the read cannot be proven, so the read does not ask for its sessions.
        const asked = keys.filter(({ host }) => !refused.has(host));
        if (asked.length > 0)
          rows.push(...(await readHours(store, asked, windowStart, observedAt, signal)));
        read.push(...keys);
      }
      const unproven = new Map<string, string>();
      const readByHost = Map.groupBy(read, ({ host }) => host);
      for (const [host, guard] of guards)
        for (const [key, reason] of unprovenSessions(
          await guard.after(signal),
          readByHost.get(host) ?? [],
          keyOf
        ))
          unproven.set(key, reason);
      const proven = read.filter(({ host, sessionId }) => !unproven.has(keyOf(host, sessionId)));
      const provenRows = rows.filter(
        ({ host, sessionId }) => !unproven.has(keyOf(host, sessionId))
      );
      const reread = new Set(read.map(({ host, sessionId }) => keyOf(host, sessionId)));
      const keep = JSON.stringify(
        current
          .filter(({ host, sessionId }) => {
            const key = keyOf(host, sessionId);
            return (!changed.has(key) || reread.has(key)) && !unproven.has(key);
          })
          .map(({ host, sessionId }) => [host, sessionId])
      );
      return (writer, generation) => {
        if (kept === null) {
          writer.run("DELETE FROM experiment_message_sessions");
          writer.run("DELETE FROM experiment_message_hours");
        }
        writer.run(dropUnkeptSessionsSql, [keep]);
        writer.run(
          `DELETE FROM experiment_message_hours AS h WHERE hour < ? OR NOT EXISTS (
            SELECT 1 FROM experiment_message_sessions s
            WHERE s.host = h.host AND s.session_id = h.session_id
          )`,
          [windowStart]
        );
        const untimed = new Set(
          provenRows.flatMap((row) => (row.hour === null ? [keyOf(row.host, row.sessionId)] : []))
        );
        const clear = writer.query(
          "DELETE FROM experiment_message_hours WHERE host = ? AND session_id = ?"
        );
        const session = writer.query(
          `INSERT INTO experiment_message_sessions (host, session_id, read_from, untimed)
           VALUES (?, ?, ?, ?)
           ON CONFLICT (host, session_id) DO UPDATE SET read_from = excluded.read_from, untimed = excluded.untimed`
        );
        for (const { host, sessionId } of proven) {
          clear.run(host, sessionId);
          session.run(host, sessionId, windowStart, untimed.has(keyOf(host, sessionId)) ? 1 : 0);
        }
        const hour = writer.query(
          "INSERT OR IGNORE INTO experiment_message_hours (host, session_id, hour) VALUES (?, ?, ?)"
        );
        for (const row of provenRows)
          if (row.hour !== null) hour.run(row.host, row.sessionId, row.hour);
        writer.run("DELETE FROM experiment_message_unproven");
        const unprovenRow = writer.query(
          "INSERT INTO experiment_message_unproven (host, session_id, reason) VALUES (?, ?, ?)"
        );
        for (const { host, sessionId } of read) {
          const reason = unproven.get(keyOf(host, sessionId));
          if (reason !== undefined) unprovenRow.run(host, sessionId, reason);
        }
        writer.run(
          `INSERT INTO experiment_message_read (singleton, generation_id, observed_at, through)
           VALUES (1, ?1, ?2, ?3)
           ON CONFLICT (singleton) DO UPDATE SET generation_id = ?1, observed_at = ?2, through = ?3`,
          [generation, observedAt, cut.to]
        );
        return undefined;
      };
    },
  };
}

const proofColumns: Record<string, readonly string[]> = {
  experiment_message_sessions: ["host", "session_id", "read_from", "untimed"],
  experiment_message_hours: ["host", "session_id", "hour"],
  experiment_message_read: ["singleton", "generation_id", "observed_at", "through"],
  experiment_message_unproven: ["host", "session_id", "reason"],
  surface_preparations: ["surface", "generation_id"],
  generation: ["id"],
  coverage: ["source", "host", "complete_through"],
};

/**
 * Whether this model has the tables and columns of the message proofs below. Each item read builds
 * all three proofs for its missing calls, so the check is one statement that a caller runs once and
 * passes to each, not one per table and proof.
 */
export function proofTablesPresent(db: Database) {
  const names = new Map<string, Set<string>>();
  for (const { table, name } of db
    .query<{ table: string; name: string }, [string]>(
      "SELECT t.value AS 'table', c.name FROM json_each(?1) t JOIN pragma_table_info(t.value) c"
    )
    .all(JSON.stringify(Object.keys(proofColumns))))
    names.set(table, (names.get(table) ?? new Set()).add(name));
  return Object.entries(proofColumns).every(([table, wanted]) =>
    wanted.every((name) => names.get(table)?.has(name))
  );
}

function checkedAlias(alias: string) {
  if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(alias))
    throw new Error(`An Experiment message proof needs a plain table alias, not ${alias}.`);
  return alias;
}

/**
 * The SQL condition, 1 or 0, that the session `<alias>.host, <alias>.session_id` was idle in the
 * window from `$from` to `$to`, so a member with no model call and no tool call there costs $0.
 * It holds only when the kept message read is of the current generation (its cut is the cut of
 * the `coverage` rows), the window ends by that read's window end (`through`, its cut's end), the
 * session is in its census from at or before `$from` (`read_from`), no committed message of the
 * session has no time, the store holds no committed message of it in an hour that meets the
 * window, and every `transcripts` coverage row of its host is complete through `$to`. Without
 * this model's tables, it is `0`.
 */
export function idleModelCostSql(
  db: Database,
  alias: string,
  present = proofTablesPresent(db)
): string {
  const a = checkedAlias(alias);
  if (!present) return "0";
  return `(EXISTS (
    SELECT 1 FROM generation imc_g
    JOIN experiment_message_read imc_r ON imc_r.generation_id = imc_g.id
    JOIN surface_preparations imc_p ON imc_p.surface = '${experimentMessageSurface}'
      AND imc_p.generation_id = imc_g.id
    JOIN experiment_message_sessions imc_s ON imc_s.host = ${a}.host AND imc_s.session_id = ${a}.session_id
    WHERE $from >= imc_s.read_from AND $to <= imc_r.through AND imc_s.untimed = 0
      AND (SELECT min(coalesce(imc_c.complete_through, -1)) FROM coverage imc_c
        WHERE imc_c.source = 'transcripts' AND imc_c.host = ${a}.host) >= $to
  ) AND NOT EXISTS (
    SELECT 1 FROM experiment_message_hours imc_h
    WHERE imc_h.host = ${a}.host AND imc_h.session_id = ${a}.session_id
      AND imc_h.hour > $from - ${hourMs} AND imc_h.hour < $to
  ))`;
}

/**
 * The SQL condition, 1 or 0, that the kept message read of the current generation holds a
 * committed message of the session `<alias>.host, <alias>.session_id` in an hour that meets the
 * window from `$from` to `$to`, or one with no time. A session it gives 1 has messages, so a
 * cost with no model call is unknown for that cause. Without this model's tables, it is `0`.
 */
export function messagesInWindowSql(
  db: Database,
  alias: string,
  present = proofTablesPresent(db)
): string {
  const a = checkedAlias(alias);
  if (!present) return "0";
  return `(EXISTS (
    SELECT 1 FROM generation mw_g
    JOIN experiment_message_read mw_r ON mw_r.generation_id = mw_g.id
    JOIN surface_preparations mw_p ON mw_p.surface = '${experimentMessageSurface}'
      AND mw_p.generation_id = mw_g.id
    JOIN experiment_message_sessions mw_s ON mw_s.host = ${a}.host AND mw_s.session_id = ${a}.session_id
    WHERE mw_s.untimed = 1 OR EXISTS (
      SELECT 1 FROM experiment_message_hours mw_h
      WHERE mw_h.host = ${a}.host AND mw_h.session_id = ${a}.session_id
        AND mw_h.hour > $from - ${hourMs} AND mw_h.hour < $to
    )
  ))`;
}

/**
 * The SQL value of the cut guard's words for the session `<alias>.host, <alias>.session_id` when
 * the kept message read of the current generation asked for its messages and the guard did not
 * prove them, else NULL. Such a session is in no census, so neither proof above holds for it, and
 * these words say why. Without this model's tables, it is `NULL`.
 */
export function messagesUnprovenSql(
  db: Database,
  alias: string,
  present = proofTablesPresent(db)
): string {
  const a = checkedAlias(alias);
  if (!present) return "NULL";
  return `(SELECT mu_u.reason FROM generation mu_g
    JOIN experiment_message_read mu_r ON mu_r.generation_id = mu_g.id
    JOIN surface_preparations mu_p ON mu_p.surface = '${experimentMessageSurface}'
      AND mu_p.generation_id = mu_g.id
    JOIN experiment_message_unproven mu_u ON mu_u.host = ${a}.host AND mu_u.session_id = ${a}.session_id)`;
}
