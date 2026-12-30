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
  HostCoverageError,
  type HostCoverageRange,
  type Params,
  partsWithinFieldLimit,
  type StoreReader,
  visibleSince,
} from "../../sources/store";
import type { ReadCut } from "../../sources/types";

/**
 * The Experiment surface keeps UTC-hour totals and timed facts for partial hours. It reads the
 * newest two days first, then fills earlier history. An incremental refresh rereads the UTC days
 * affected by tool changes and the costs of sessions with usage writes or resets, after checking
 * the selected hosts before and after the read.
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
  {
    id: "experiment.012",
    sql: `
      CREATE TABLE experiment_tool_slices (
        host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL, class TEXT NOT NULL,
        slices TEXT NOT NULL, PRIMARY KEY (host, session_id, hour, class)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_tool_slices_hour ON experiment_tool_slices (hour);
      CREATE TABLE experiment_cost_points (
        host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL,
        points TEXT NOT NULL, PRIMARY KEY (host, session_id, hour)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_cost_points_hour ON experiment_cost_points (hour);
      CREATE TABLE experiment_call_snapshot (
        generation TEXT PRIMARY KEY, through INTEGER NOT NULL
      ) WITHOUT ROWID, STRICT;
    `,
  },
  {
    id: "experiment.014",
    sql: "CREATE TABLE experiment_held_call_hosts (host TEXT PRIMARY KEY) WITHOUT ROWID, STRICT;",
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
const hourOffset = integer.pipe(z.int().min(0).max(hourMs));
const toolRow = z.object({
  ...session,
  class: z.string().min(1),
  ms: integer.pipe(z.int().nonnegative()),
  calls: integer.pipe(z.int().nonnegative()),
  slices: z.array(z.tuple([hourOffset, hourOffset, z.union([z.literal(0), z.literal(1)])])),
});
const costRow = z.object({
  ...session,
  usd: z.number(),
  unpriced: integer.pipe(z.int().nonnegative()),
  points: z.array(z.tuple([hourOffset, z.number().nullable()])),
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
 * Tool time for all sessions or the listed session days, split by class and UTC hour. Each
 * tuple stores the clipped start and end offsets and whether the call started in that hour.
 */
const toolHours = (keyed: boolean) => `/* experiment:tools */
  WITH calls AS (
    SELECT host, session_id, class, started,
      toUnixTimestamp64Milli(started_at) AS started_ms,
      greatest(started_ms, toInt64(toUnixTimestamp(toDateTime(day, 'UTC'))) * 1000) AS day_start,
      greatest(day_start, {from:Int64}) AS s,
      least(day_start + toInt64(round(seconds * 1000)), {to:Int64}) AS e
    FROM events.tool_call_days_scoped(since = {since:String}, until = {until:String},
      hosts = {hosts:Array(String)}, days = ${keyed ? "{days:Array(Date)}" : "[]"}, starts_only = false)${
        keyed
          ? `\n    WHERE (host, session_id) IN (${sessionKeys}) AND (host, session_id, day) IN (${dayKeys})`
          : ""
      }
  ), clipped AS (
    SELECT host, session_id, class, h AS hour,
      greatest(s, h) - h AS slice_start,
      least(e, h + ${hourMs}) - h AS slice_end,
      toUInt8(started = 1 AND started_ms >= {from:Int64} AND started_ms >= h) AS starts_here
    FROM calls
    ARRAY JOIN range(intDiv(s, ${hourMs}) * ${hourMs}, greatest(s, e), ${hourMs}) AS h
    WHERE e > s
  )
  SELECT host, session_id AS sessionId, class, hour,
    toInt64(sum(slice_end - slice_start)) AS ms,
    toUInt32(sum(starts_here)) AS calls,
    groupArray(tuple(toUInt32(slice_start), toUInt32(slice_end), starts_here)) AS slices
  FROM clipped
  GROUP BY host, session_id, class, hour`;

export const toolHoursSql = toolHours(false);

/**
 * Hourly model cost and the offset and nullable price of each call in a committed batch, by the
 * store's spend rule (API design, "Conditions TELEM set"): a call is one raw file and response ID,
 * or line where none, dated at its first row, its price the sum of its rows, and priced when any
 * row is. A call's rows can fall on both sides of the window, so the rows read are all those of
 * each session that has a row in it. A negative row keeps its call negative, so the read model
 * can refuse it instead of hiding it in a positive sum.
 */
const costHoursSql = (keyed: boolean) => `/* experiment:cost */
  WITH committed AS (
    SELECT host, batch FROM transcripts.loads FINAL
    WHERE host IN {hosts:Array(String)} AND loaded_at < fromUnixTimestamp64Milli({observed:Int64})
  ), calls AS (
    SELECT host, session_id, toUnixTimestamp64Milli(min(assumeNotNull(ts))) AS at,
      if(countIf(cost_usd < 0) > 0, minIf(cost_usd, cost_usd < 0), sum(cost_usd)) AS price
    FROM usage
    WHERE host IN {hosts:Array(String)} AND ts IS NOT NULL
      AND (host, batch) IN (SELECT host, batch FROM committed)
      AND (host, session_id) IN (
        SELECT host, session_id FROM usage
        WHERE host IN {hosts:Array(String)}${keyed ? ` AND (host, session_id) IN (${sessionKeys})` : ""}
          AND ts >= fromUnixTimestamp64Milli({from:Int64}) AND ts < fromUnixTimestamp64Milli({to:Int64})
          AND (host, batch) IN (SELECT host, batch FROM committed))
    GROUP BY host, session_id, raw_file, ifNull(response_id, toString(raw_line))
    HAVING at >= {from:Int64} AND at < {to:Int64}
  )
  SELECT host, session_id AS sessionId, intDiv(at, ${hourMs}) * ${hourMs} AS hour,
    sum(ifNull(price, 0)) AS usd, toUInt32(countIf(price IS NULL)) AS unpriced,
    groupArray(tuple(toUInt32(at - hour), price)) AS points
  FROM calls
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

export const hostLoadsSql = `/* experiment:host-loads */
  SELECT toString(s.host) AS host, toString(count()) AS starts,
    toString(max(s.batch)) AS latest, toUInt8(countIf((s.host, s.batch) NOT IN (
      SELECT host, batch FROM transcripts.loads WHERE host IN {hosts:Array(String)}
    )) > 0) AS open
  FROM transcripts.load_starts AS s
  WHERE s.host IN {hosts:Array(String)}
  GROUP BY s.host`;
const hostLoad = z.object({
  host: z.string().min(1),
  starts: z.string().regex(/^[1-9]\d*$/),
  latest: z.string().regex(/^\d+$/),
  open: z.union([z.literal(0), z.literal(1)]),
});
type HostLoad = z.output<typeof hostLoad>;

async function hostLoads(store: StoreReader, hosts: readonly string[], signal: AbortSignal) {
  const loads = new Map<string, HostLoad>();
  if (hosts.length === 0) return loads;
  for await (const row of store(
    hostLoadsSql,
    { hosts },
    decoder("host load", hostLoad),
    signal,
    executionSeconds
  ))
    loads.set(row.host, row);
  return loads;
}

function loadOverlaps(before: HostLoad | undefined, after: HostLoad | undefined) {
  return (
    before?.open === 1 ||
    after?.open === 1 ||
    before?.starts !== after?.starts ||
    before?.latest !== after?.latest
  );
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
    collect(store(toolHoursSql, params, decoder("tool hour", toolRow), signal, executionSeconds)),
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
        toolHours(true),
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
  const slices = db.query("INSERT INTO experiment_tool_slices VALUES (?, ?, ?, ?, ?)");
  for (const row of tools) {
    tool.run(row.host, row.sessionId, row.hour, row.class, row.ms, row.calls);
    slices.run(row.host, row.sessionId, row.hour, row.class, JSON.stringify(row.slices));
  }
  const cost = db.query(
    "INSERT INTO experiment_cost_hours (host, session_id, hour, usd, unpriced) VALUES (?, ?, ?, ?, ?)"
  );
  const points = db.query("INSERT INTO experiment_cost_points VALUES (?, ?, ?, ?)");
  for (const row of costs) {
    const usd = row.points.some(([, price]) => price !== null && price < 0) ? -1 : row.usd;
    cost.run(row.host, row.sessionId, row.hour, usd, row.unpriced);
    points.run(row.host, row.sessionId, row.hour, JSON.stringify(row.points));
  }
}

/** Replaces the hours from the part's start to its end with the part's rows. */
function writePart(db: Database, part: Part) {
  for (const table of callTables)
    db.run(`DELETE FROM ${table} WHERE hour >= ? AND hour < ?`, [part.from, part.to]);
  insertRows(db, part.tools, part.costs);
}

const callTables = [
  "experiment_tool_hours",
  "experiment_cost_hours",
  "experiment_tool_slices",
  "experiment_cost_points",
] as const;

/** The last instant covered by the saved call times, if this preparation stored them. */
export function timedCallsThrough(db: Database, generation: string | null | undefined) {
  return (
    db
      .query<{ through: number }, [string | null]>(
        "SELECT through FROM experiment_call_snapshot WHERE generation = ?"
      )
      .get(generation ?? null)?.through ?? null
  );
}

function keepCallSnapshot(db: Database, generation: string, through: number) {
  db.run("DELETE FROM experiment_call_snapshot");
  db.run("INSERT INTO experiment_call_snapshot VALUES (?, ?)", [generation, through]);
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
  const before = await hostLoads(store, hosts, signal);
  const open = hosts.filter((host) => before.get(host)?.open === 1);
  if (open.length > 0)
    refuseCut(
      { proven: false, hosts: open.map((host) => ({ host, status: "open_load" })), sessions: [] },
      range
    );
  const result = await read();
  refuseCut(await guard.after(signal, { waitForOpenLoads: false }), range);
  const after = await hostLoads(store, hosts, signal);
  const overlapping = hosts.filter((host) => loadOverlaps(before.get(host), after.get(host)));
  if (overlapping.length > 0)
    throw new HostCoverageError(
      overlapping.map((host) => ({ host, status: "open_load" })),
      0,
      range
    );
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
            : planRead(
                cut,
                last,
                timedCallsThrough(db, last?.generation) !== null &&
                  hosts.join("\n") === kept.join("\n"),
                keptWindow
              );
        const dropOld = (writer: Database) => {
          for (const table of callTables)
            writer.run(`DELETE FROM ${table} WHERE hour < ?`, [windowStart]);
        };
        if (plan.fresh) {
          const part = await atCut(store, loadWait, hosts, range(plan.from), signal, () =>
            readPart(store, hosts, plan.from, cut.to, observed, signal)
          );
          const write: WriteGeneration = (writer, generation) => {
            for (const table of callTables) writer.run(`DELETE FROM ${table}`);
            writer.run("DELETE FROM experiment_held_call_hosts");
            writer.run("DELETE FROM experiment_read_hosts");
            const host = writer.query("INSERT INTO experiment_read_hosts (host) VALUES (?)");
            for (const name of hosts) host.run(name);
            writePart(writer, part);
            keepWindow(writer, windowStart, cut.to);
            keepCallSnapshot(writer, generation, cut.to);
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
          const tools = (["experiment_tool_hours", "experiment_tool_slices"] as const).map(
            (table) =>
              writer.query(
                `DELETE FROM ${table} WHERE host = ? AND session_id = ? AND hour >= ? AND hour < ?`
              )
          );
          const costs = (["experiment_cost_hours", "experiment_cost_points"] as const).map(
            (table) => writer.query(`DELETE FROM ${table} WHERE host = ? AND session_id = ?`)
          );
          for (const { host, sessionId, days } of changes) {
            for (const cost of costs) cost.run(host, sessionId);
            for (const day of days)
              for (const tool of tools) tool.run(host, sessionId, day, day + dayMs);
          }
          insertRows(writer, read.tools, read.costs);
          keepWindow(writer, windowStart, cut.to);
          keepCallSnapshot(writer, generation, cut.to);
          prove(writer, generation, Math.max(windowStart, last?.completeFrom ?? windowStart));
          return undefined;
        };
      },
      async prepareHistory(cut, signal, { db, generation, last }) {
        const to = last?.completeFrom ?? null;
        if (to === null || timedCallsThrough(db, last?.generation) === null) return null;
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
