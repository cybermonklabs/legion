import type { Database } from "bun:sqlite";
import { z } from "zod";
import type {
  Migration,
  PartialWrite,
  RefreshStep,
  SurfaceStepContext,
  WriteGeneration,
} from "../../model";
import { publishExperimentHostProof } from "../../model/experiment-refusals";
import { surfacePreparation } from "../../model/surface-steps";
import { cutGuard, type OpenLoadWait, openLoadWait, refuseCut } from "../../sources/cut-guard";
import { unavailableReplicaStatus, withReplicaScope } from "../../sources/replica";
import {
  type HostCoverageRange,
  type Params,
  partsWithinFieldLimit,
  type StoreReader,
  visibleSince,
} from "../../sources/store";
import type { ReadCut } from "../../sources/types";

/**
 * The Experiment surface keeps, for each session of a host with experiment members, its tool time
 * by the pipeline's class of tool call and its model cost, per UTC hour. A first read takes the
 * newest two days, and the writer's wait fills the rest of the window one older day at a time; so
 * does a refresh whose window starts before the first hour of the window that the last kept read
 * covered (`experiment_read_window`), because no read took the hours before that start.
 * After that, a refresh reads only what the store loaded since the earlier of the surface's last
 * kept read and that read's window end, less the store's visibility margin
 * (`transcripts.loads`): the sessions those batches wrote (`events.session_batches`), and the UTC
 * days their tool calls span. It reads again each such session's tool time on each such day and on
 * each later day it kept hours on, because the pipeline's view keeps a call's time per day and a
 * call's new version can end earlier than its old one. It reads cost over the window for those
 * sessions and for any session with a committed usage write or usage reset in the same interval.
 * Every other hour stays as it was read. A list of keys longer than the store's form field is read
 * in parts, and nothing is kept until every part is read. The keyed tool read constrains both host
 * and session so the view's sort key can skip other sessions on those days.
 * Each read's statements, the change read's too, run between two checks of their hosts by the cut
 * guard at the cut's observation: a host whose loads before the cut it does not prove (none, one
 * still loading when the cut is 30 minutes old, or a change between the checks) fails the step, so
 * the kept rows and the last kept read stay. A full file reset refreshes that session's tool time
 * on every day of the window.
 */
export const experimentSurface = "experiment";

export const migrations: readonly Migration[] = [
  {
    id: "experiment.001",
    sql: `
      CREATE TABLE experiment_tool_hours (
        host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL, class TEXT NOT NULL,
        ms INTEGER NOT NULL, calls INTEGER NOT NULL,
        PRIMARY KEY (host, session_id, hour, class)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_tool_hours_hour ON experiment_tool_hours (hour);
      CREATE TABLE experiment_cost_hours (
        host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL,
        usd REAL NOT NULL, unpriced INTEGER NOT NULL,
        PRIMARY KEY (host, session_id, hour)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_cost_hours_hour ON experiment_cost_hours (hour);
      CREATE TABLE experiment_read_hosts (host TEXT PRIMARY KEY) WITHOUT ROWID, STRICT;
    `,
  },
  {
    id: "experiment.window.002",
    sql: `
      DROP TABLE IF EXISTS experiment_read_window;
      CREATE TABLE experiment_read_window (
        id INTEGER PRIMARY KEY CHECK (id = 1), read_from INTEGER NOT NULL, read_to INTEGER NOT NULL
      ) STRICT;
    `,
  },
];

export const hourMs = 3_600_000;
const dayMs = 86_400_000;
const executionSeconds = 120;
/** After a gap this long since the last kept read, a refresh starts again from the newest days. */
const freshAfterMs = 3 * dayMs;

const integer = z
  .union([
    z.number(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number),
  ])
  .pipe(z.int());
const session = { host: z.string().min(1), sessionId: z.string().min(1), hour: integer };
const toolRow = z.object({
  ...session,
  class: z.string().min(1),
  ms: integer.pipe(z.int().nonnegative()),
  calls: integer.pipe(z.int().nonnegative()),
});
const costRow = z.object({
  ...session,
  usd: z.number().nonnegative(),
  unpriced: integer.pipe(z.int().nonnegative()),
});
const changeRow = z.object({
  host: z.string().min(1),
  sessionId: z.string().min(1),
  days: z.array(integer),
  whole: integer,
});
type ToolRow = z.output<typeof toolRow>;
type CostRow = z.output<typeof costRow>;
type ChangeRow = z.output<typeof changeRow>;

function decoder<S extends z.ZodType>(name: string, schema: S) {
  return (raw: unknown): z.output<S> => {
    const parsed = schema.safeParse(raw);
    if (!parsed.success)
      throw new Error(`The activity store returned an invalid Experiment ${name} row.`);
    return parsed.data;
  };
}

/** `YYYY-MM-DD HH:MM:SS` and `YYYY-MM-DD` in UTC: the view's day parameters. */
const viewTime = (ms: number) => new Date(ms).toISOString().slice(0, 19).replace("T", " ");
const viewDay = (ms: number) => new Date(ms).toISOString().slice(0, 10);

const sessionKeys =
  "SELECT arrayJoin(arrayZip({keyHosts:Array(String)}, {keySessions:Array(String)}))";
const dayKeys =
  "SELECT arrayJoin(arrayZip({keyHosts:Array(String)}, {keySessions:Array(String)}, {keyDays:Array(Date)}))";

/**
 * Each session's tool time from `{from}` to `{to}`, split by UTC hour and by the pipeline's class,
 * for every session or only the listed sessions on the listed days. A view row holds a call's time
 * inside one UTC day (`seconds`); a call that crosses midnight continues on the next day's row from
 * its start. So a row runs from the later of its start and its day's start, for its `seconds`. A
 * call counts once, in the hour it started.
 */
const toolHoursSql = (keyed: boolean) => `/* experiment:tools */
  WITH calls AS (
    SELECT host, session_id, class, started,
      greatest(toUnixTimestamp64Milli(started_at), toInt64(toUnixTimestamp(toDateTime(day, 'UTC'))) * 1000) AS s,
      least(s + toInt64(round(seconds * 1000)), {to:Int64}) AS e
    FROM events.tool_call_days_scoped(since = {since:String}, until = {until:String},
      hosts = {hosts:Array(String)}, days = ${keyed ? "{days:Array(Date)}" : "[]"}, starts_only = false)${
        keyed
          ? `\n    WHERE (host, session_id) IN (${sessionKeys}) AND (host, session_id, day) IN (${dayKeys})`
          : ""
      }
  )
  SELECT host, session_id AS sessionId, class, h AS hour,
    toInt64(sum(least(e, h + ${hourMs}) - greatest(s, h))) AS ms,
    toUInt32(countIf(started = 1 AND s >= h)) AS calls
  FROM calls
  ARRAY JOIN range(intDiv(greatest(s, {from:Int64}), ${hourMs}) * ${hourMs}, e, ${hourMs}) AS h
  WHERE e > s
  GROUP BY host, session_id, class, h`;

/**
 * Each session's model cost from `{from}` to `{to}` by UTC hour, and its calls with no price, of
 * the batches loaded before `{observed}`; for every session or only the listed sessions.
 */
const costHoursSql = (keyed: boolean) => `/* experiment:cost */
  SELECT host, session_id AS sessionId, intDiv(toUnixTimestamp64Milli(ts), ${hourMs}) * ${hourMs} AS hour,
    sum(ifNull(cost_usd, 0)) AS usd, toUInt32(countIf(cost_usd IS NULL)) AS unpriced
  FROM usage
  WHERE host IN {hosts:Array(String)}${keyed ? `\n    AND (host, session_id) IN (${sessionKeys})` : ""}
    AND ts >= fromUnixTimestamp64Milli({from:Int64}) AND ts < fromUnixTimestamp64Milli({to:Int64})
    AND (host, batch) IN (SELECT host, batch FROM transcripts.loads FINAL
      WHERE host IN {hosts:Array(String)} AND loaded_at < fromUnixTimestamp64Milli({observed:Int64}))
  GROUP BY host, session_id, hour`;

/**
 * What the batches loaded from `{since}` to `{observed}` changed: sessions with writes or resets,
 * the UTC days on which their tool calls hold time (as `events.tool_call_days_mv` splits a call
 * into at most 32 days from its start), and whether a full file reset can change time on any day
 * (`whole`). Usage-only changes add a session with no tool days. `days` holds day starts in milliseconds.
 */
export const changesSql = `/* experiment:changes */
  WITH loaded AS (
    SELECT host, batch FROM transcripts.loads FINAL
    WHERE host IN {hosts:Array(String)} AND loaded_at >= fromUnixTimestamp64Milli({since:Int64})
      AND loaded_at < fromUnixTimestamp64Milli({observed:Int64})
  ), written AS (
    SELECT DISTINCT host, session_id FROM events.session_batches
    WHERE host IN {hosts:Array(String)} AND (host, batch) IN (SELECT host, batch FROM loaded)
  ), call_days AS (
    SELECT host, session_id, toDate(start) + arrayJoin(range(toUInt32(dateDiff('day', toDate(start),
        toDate(if(finish > start, finish - toIntervalMillisecond(1), start))) + 1))) AS day
    FROM (
      SELECT host, session_id, assumeNotNull(started_at) AS start,
        least(greatest(ifNull(ended_at, start), start), toDateTime64(toDate(start) + 32, 3, 'UTC')) AS finish
      FROM transcripts.tool_calls
      WHERE (host, session_id) IN (SELECT host, session_id FROM written)
        AND (host, batch) IN (SELECT host, batch FROM loaded) AND started_at IS NOT NULL
    )
  ), reset AS (
    SELECT host, session_id, max(isNull(scope)) AS whole FROM transcripts.resets
    WHERE host IN {hosts:Array(String)} AND (host, batch) IN (SELECT host, batch FROM loaded)
      AND (scope IS NULL OR scope = 'usage')
    GROUP BY host, session_id
  )
  SELECT host, sessionId, groupUniqArrayIf(day, day >= 0) AS days, max(whole) AS whole FROM (
    SELECT host, session_id AS sessionId, toInt64(-1) AS day, toUInt8(0) AS whole FROM written
    UNION ALL SELECT host, session_id, toInt64(toUnixTimestamp(toDateTime(day, 'UTC'))) * 1000, 0
      FROM call_days
    UNION ALL SELECT host, session_id, toInt64(-1), whole FROM reset
    UNION ALL SELECT DISTINCT host, session_id, toInt64(-1), toUInt8(0) FROM transcripts.usage
      WHERE host IN {hosts:Array(String)} AND (host, batch) IN (SELECT host, batch FROM loaded)
  )
  GROUP BY host, sessionId`;

interface Part {
  from: number;
  to: number;
  tools: ToolRow[];
  costs: CostRow[];
}

interface Change {
  host: string;
  sessionId: string;
  days: number[];
}

async function collect<T>(rows: AsyncIterable<T>) {
  const all: T[] = [];
  for await (const row of rows) all.push(row);
  return all;
}

async function readPart(
  store: StoreReader,
  hosts: readonly string[],
  from: number,
  to: number,
  observed: number,
  signal: AbortSignal
): Promise<Part> {
  // The view reads every host when `hosts` is empty, so no host means no read.
  if (hosts.length === 0 || from >= to) return { from, to, tools: [], costs: [] };
  const params: Params = {
    hosts,
    from,
    to,
    observed,
    since: viewTime(from),
    until: viewTime(to - 1),
  };
  const [tools, costs] = await Promise.all([
    collect(
      store(toolHoursSql(false), params, decoder("tool hour", toolRow), signal, executionSeconds)
    ),
    collect(
      store(costHoursSql(false), params, decoder("cost hour", costRow), signal, executionSeconds)
    ),
  ]);
  return { from, to, tools, costs };
}

async function readChanges(
  store: StoreReader,
  hosts: readonly string[],
  changes: readonly Change[],
  from: number,
  to: number,
  observed: number,
  signal: AbortSignal
): Promise<{ tools: ToolRow[]; costs: CostRow[] }> {
  const keys = changes.flatMap(({ host, sessionId, days }) =>
    days.map((day) => ({ host, sessionId, day }))
  );
  const readTools = async () => {
    const tools: ToolRow[] = [];
    for (const part of partsWithinFieldLimit(keys, ({ host, sessionId, day }) => [
      host,
      sessionId,
      viewDay(day),
    ])) {
      const days = [...new Set(part.map(({ day }) => day))].sort((a, b) => a - b);
      const first = days[0] ?? from;
      const last = days.at(-1) ?? from;
      for await (const row of store(
        toolHoursSql(true),
        {
          hosts,
          from,
          to,
          since: viewTime(Math.max(from, first)),
          until: viewTime(Math.min(to, last + dayMs) - 1),
          days: days.map(viewDay),
          keyHosts: part.map(({ host }) => host),
          keySessions: part.map(({ sessionId }) => sessionId),
          keyDays: part.map(({ day }) => viewDay(day)),
        },
        decoder("tool hour", toolRow),
        signal,
        executionSeconds
      ))
        tools.push(row);
    }
    return tools;
  };
  const readCosts = async () => {
    const costs: CostRow[] = [];
    for (const part of partsWithinFieldLimit(changes, ({ host, sessionId }) => [host, sessionId]))
      for await (const row of store(
        costHoursSql(true),
        {
          hosts,
          from,
          to,
          observed,
          keyHosts: part.map(({ host }) => host),
          keySessions: part.map(({ sessionId }) => sessionId),
        },
        decoder("cost hour", costRow),
        signal,
        executionSeconds
      ))
        costs.push(row);
    return costs;
  };
  const [tools, costs] = await Promise.all([readTools(), readCosts()]);
  return { tools, costs };
}

function insertRows(db: Database, tools: readonly ToolRow[], costs: readonly CostRow[]) {
  const tool = db.query(
    "INSERT INTO experiment_tool_hours (host, session_id, hour, class, ms, calls) VALUES (?, ?, ?, ?, ?, ?)"
  );
  for (const row of tools)
    tool.run(row.host, row.sessionId, row.hour, row.class, row.ms, row.calls);
  const cost = db.query(
    "INSERT INTO experiment_cost_hours (host, session_id, hour, usd, unpriced) VALUES (?, ?, ?, ?, ?)"
  );
  for (const row of costs) cost.run(row.host, row.sessionId, row.hour, row.usd, row.unpriced);
}

/** Replaces the hours from the part's start to its end with the part's rows. */
function writePart(db: Database, part: Part) {
  for (const table of ["experiment_tool_hours", "experiment_cost_hours"])
    db.run(`DELETE FROM ${table} WHERE hour >= ? AND hour < ?`, [part.from, part.to]);
  insertRows(db, part.tools, part.costs);
}

function readKeptHosts(db: Database) {
  return db
    .query<{ host: string }, []>("SELECT host FROM experiment_read_hosts ORDER BY host")
    .all()
    .map(({ host }) => host);
}

function checkExperimentHosts(
  generation: SurfaceStepContext["generation"],
  hosts: readonly string[]
) {
  if (hosts.length === 0 && generation.hasExperimentMembers())
    throw new Error("Experiment members have no host to read.");
  return hosts;
}

const floorHour = (ms: number) => Math.floor(ms / hourMs) * hourMs;

async function atCut<T>(
  store: StoreReader,
  wait: OpenLoadWait | null,
  hosts: readonly string[],
  range: HostCoverageRange,
  signal: AbortSignal,
  read: () => Promise<T>
): Promise<T> {
  const guard = cutGuard(store, {
    observedAt: range.observedAt,
    depends: {},
    ...(wait === null ? {} : { wait }),
  });
  refuseCut(await guard.hosts(hosts, signal), range);
  const result = await read();
  refuseCut(await guard.after(signal, { waitForOpenLoads: false }), range);
  return result;
}
const floorDay = (ms: number) => Math.floor(ms / dayMs) * dayMs;

/**
 * Whether a refresh reads the newest days of every session again (`fresh`, from `from`), or only
 * what the store loaded since `since`: the earlier of the last kept read and the end of the window
 * it covered (`kept`), less the visibility margin. A row after the window end but loaded before the
 * read was not kept, and a batch the read replica showed late was not seen. A window that starts
 * before the first hour of the kept window, or a model that keeps no window, reads fresh: no read
 * took the hours before that start.
 */
export function planRead(
  cut: Pick<ReadCut, "from" | "to">,
  last: SurfaceStepContext["last"],
  sameHosts: boolean,
  kept: { from: number; to: number } | null
): { fresh: true; from: number } | { fresh: false; since: number } {
  const observed = last?.generation != null ? (last.observedAt ?? null) : null;
  if (
    observed !== null &&
    kept !== null &&
    sameHosts &&
    floorHour(cut.from) >= kept.from &&
    cut.to - observed <= freshAfterMs
  )
    return { fresh: false, since: visibleSince(Math.min(observed, kept.to)) };
  return { fresh: true, from: Math.max(floorHour(cut.from), floorDay(cut.to) - dayMs) };
}

function changedDays(
  rows: readonly ChangeRow[],
  from: number,
  to: number,
  keptDays: (host: string, sessionId: string, since: number) => number[]
): Change[] {
  const windowDays: number[] = [];
  for (let day = floorDay(from); day < to; day += dayMs) windowDays.push(day);
  return rows.map(({ host, sessionId, days, whole }) => {
    if (whole > 0) return { host, sessionId, days: windowDays };
    const changed = days.filter((day) => day + dayMs > from && day < to);
    const earliest = Math.min(...changed);
    const later = changed.length === 0 ? [] : keptDays(host, sessionId, earliest);
    return {
      host,
      sessionId,
      days: [...new Set([...changed, ...later])].sort((a, b) => a - b),
    };
  });
}

const keepWindow = (writer: Database, from: number, to: number) =>
  writer.run(
    "INSERT INTO experiment_read_window (id, read_from, read_to) VALUES (1, ?1, ?2) ON CONFLICT (id) DO UPDATE SET read_from = ?1, read_to = ?2",
    [from, to]
  );

/**
 * The Experiment surface's refresh step. A host check that finds only open loads waits for them to
 * commit as `openLoadWait` says (`null`: refuse at once); the step's budget ends its signal.
 */
export function refresh(
  store: StoreReader,
  { openLoadWait: loadWait = openLoadWait }: { openLoadWait?: OpenLoadWait | null } = {}
): readonly RefreshStep[] {
  return [
    {
      surface: experimentSurface,
      async prepare(
        cut,
        signal,
        { db, generation, last, resetCheckpoint }
      ): Promise<WriteGeneration | PartialWrite> {
        const hosts = checkExperimentHosts(generation, generation.experimentHosts());
        const kept = readKeptHosts(db);
        const windowStart = floorHour(cut.from);
        const observed = cut.observedAt ?? cut.to;
        const before = resetCheckpoint ? surfacePreparation(db, experimentSurface) : last;
        const range = (from: number): HostCoverageRange => ({
          from,
          to: cut.to,
          observedAt: observed,
        });
        const prove = (writer: Database, generation: string, from: number) =>
          publishExperimentHostProof(
            writer,
            before,
            { generation, observedAt: observed },
            hosts,
            range(from)
          );
        const keptWindow =
          db
            .query<{ from: number; to: number }, []>(
              `SELECT read_from AS "from", read_to AS "to" FROM experiment_read_window WHERE id = 1`
            )
            .get() ?? null;
        const plan =
          hosts.length === 0
            ? { fresh: true as const, from: cut.from }
            : planRead(cut, last, hosts.join("\n") === kept.join("\n"), keptWindow);
        const dropOld = (writer: Database) => {
          writer.run("DELETE FROM experiment_tool_hours WHERE hour < ?", [windowStart]);
          writer.run("DELETE FROM experiment_cost_hours WHERE hour < ?", [windowStart]);
        };
        if (plan.fresh) {
          const part = await atCut(store, loadWait, hosts, range(plan.from), signal, () =>
            readPart(store, hosts, plan.from, cut.to, observed, signal)
          );
          const write: WriteGeneration = (writer, generation) => {
            writer.run("DELETE FROM experiment_tool_hours");
            writer.run("DELETE FROM experiment_cost_hours");
            writer.run("DELETE FROM experiment_read_hosts");
            const host = writer.query("INSERT INTO experiment_read_hosts (host) VALUES (?)");
            for (const name of hosts) host.run(name);
            writePart(writer, part);
            keepWindow(writer, windowStart, cut.to);
            prove(writer, generation, plan.from);
            return undefined;
          };
          return { write, completeFrom: plan.from, invalidates: true };
        }
        const keptDays = db.query<{ day: number }, [string, string, number]>(
          `SELECT DISTINCT hour / ${dayMs} * ${dayMs} AS day FROM experiment_tool_hours
           WHERE host = ? AND session_id = ? AND hour >= ? ORDER BY day`
        );
        const { changes, read } = await atCut(
          store,
          loadWait,
          hosts,
          range(windowStart),
          signal,
          async () => {
            const changes = changedDays(
              await collect(
                store(
                  changesSql,
                  { hosts, since: plan.since, observed },
                  decoder("change", changeRow),
                  signal,
                  executionSeconds
                )
              ),
              windowStart,
              cut.to,
              (host, sessionId, since) =>
                keptDays
                  .all(host, sessionId, since)
                  .map(({ day }) => day)
                  .filter((day) => day < cut.to)
            );
            const read = await readChanges(
              store,
              hosts,
              changes,
              windowStart,
              cut.to,
              observed,
              signal
            );
            return { changes, read };
          }
        );
        return (writer, generation) => {
          dropOld(writer);
          const tools = writer.query(
            "DELETE FROM experiment_tool_hours WHERE host = ? AND session_id = ? AND hour >= ? AND hour < ?"
          );
          const costs = writer.query(
            "DELETE FROM experiment_cost_hours WHERE host = ? AND session_id = ?"
          );
          for (const { host, sessionId, days } of changes) {
            costs.run(host, sessionId);
            for (const day of days) tools.run(host, sessionId, day, day + dayMs);
          }
          insertRows(writer, read.tools, read.costs);
          keepWindow(writer, windowStart, cut.to);
          prove(writer, generation, Math.max(windowStart, last?.completeFrom ?? windowStart));
          return undefined;
        };
      },
      async prepareHistory(cut, signal, { db, generation, last }) {
        const to = last?.completeFrom ?? null;
        if (to === null) return null;
        const from = Math.max(floorHour(cut.from), floorDay(to - 1));
        if (from >= to) return null;
        const hosts = checkExperimentHosts(generation, readKeptHosts(db));
        const observed = cut.observedAt ?? cut.to;
        const range = { from, to, observedAt: observed };
        const { part, unavailable } = await withReplicaScope(async () => {
          if (hosts.length > 0) await store.proveReplica?.(signal);
          const part = await atCut(store, loadWait, hosts, range, signal, () =>
            readPart(store, hosts, from, to, observed, signal)
          );
          if (hosts.length > 0) await store.proveReplica?.(signal);
          return { part, unavailable: unavailableReplicaStatus() };
        }, "experimentHistory")();
        const write: WriteGeneration = (writer) => {
          writePart(writer, part);
          if (last && unavailable.length === 0)
            publishExperimentHostProof(writer, last, last, hosts, range);
          return undefined;
        };
        const completeFrom = from <= cut.from ? null : from;
        if (unavailable.length > 0)
          return { write, completeFrom, unavailableReplicaSources: unavailable };
        return completeFrom === null ? write : { write, completeFrom };
      },
    },
  ];
}
