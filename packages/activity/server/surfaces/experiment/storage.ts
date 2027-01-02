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
import {
  proveExperimentToolReplica,
  ReplicaCutError,
  requireReplicaScope,
  unavailableReplicaStatus,
  withReplicaScope,
} from "../../sources/replica";
import {
  HostCoverageError,
  type HostCoverageRange,
  type Params,
  partsWithinFieldLimit,
  type StoreReader,
  StoreResponseError,
  visibleSince,
} from "../../sources/store";
import type { ReadCut } from "../../sources/types";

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
  {
    id: "experiment.tool-cut.003",
    sql: `
      ALTER TABLE experiment_tool_hours ADD COLUMN observed_at INTEGER;
      ALTER TABLE experiment_read_window ADD COLUMN tool_cut INTEGER;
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

const viewTime = (ms: number) => new Date(ms).toISOString();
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
      greatest(started_ms, toUnixTimestamp64Milli(toDateTime64(day, 3, 'UTC')), {from:Int64}) AS s,
      least(toUnixTimestamp64Milli(ended_at),
        toUnixTimestamp64Milli(toDateTime64(day + 1, 3, 'UTC')), {to:Int64}) AS e
    FROM events.tool_call_days_at_cut_v1(since = {since:String}, until = {until:String},
      hosts = {hosts:Array(String)}, days = ${keyed ? "{days:Array(Date)}" : "[]"}, starts_only = false,
      key_hosts = ${keyed ? "{keyHosts:Array(String)}" : "[]"},
      key_sessions = ${keyed ? "{keySessions:Array(String)}" : "[]"},
      observed_at = fromUnixTimestamp64Milli({observed:Int64}, 'UTC'))${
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

export const changesSql = `/* experiment:changes */
  WITH loaded AS (
    SELECT host, batch FROM transcripts.loads FINAL
    WHERE host IN {hosts:Array(String)} AND loaded_at >= fromUnixTimestamp64Milli({since:Int64})
      AND loaded_at < fromUnixTimestamp64Milli({observed:Int64})
  ), written AS (
    SELECT host, session_id FROM events.session_batches
    WHERE host IN {hosts:Array(String)} AND (host, batch) IN (SELECT host, batch FROM loaded)
    GROUP BY host, session_id
  ), reset AS (
    SELECT host, session_id, max(isNull(scope)) AS whole FROM transcripts.resets
    WHERE host IN {hosts:Array(String)} AND (host, batch) IN (SELECT host, batch FROM loaded)
      AND (scope IS NULL OR scope = 'usage')
    GROUP BY host, session_id
  )
  SELECT host, sessionId, emptyArrayInt64() AS days, max(whole) AS whole FROM (
    SELECT host, session_id AS sessionId, toUInt8(1) AS whole FROM written
    UNION ALL SELECT host, session_id, whole FROM reset
    UNION ALL SELECT DISTINCT host, session_id, toUInt8(0) FROM transcripts.usage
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
    until: viewTime(to),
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
          observed,
          since: viewTime(Math.max(from, first)),
          until: viewTime(Math.min(to, last + dayMs)),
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

function insertRows(
  db: Database,
  tools: readonly ToolRow[],
  costs: readonly CostRow[],
  observed: number
) {
  const tool = db.query(
    `INSERT INTO experiment_tool_hours (host, session_id, hour, class, ms, calls, observed_at)
     VALUES (?, ?, ?, ?, ?, ?, ?)`
  );
  const slices = db.query("INSERT INTO experiment_tool_slices VALUES (?, ?, ?, ?, ?)");
  for (const row of tools) {
    tool.run(row.host, row.sessionId, row.hour, row.class, row.ms, row.calls, observed);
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
function writePart(db: Database, part: Part, observed: number) {
  for (const table of callTables)
    db.run(`DELETE FROM ${table} WHERE hour >= ? AND hour < ?`, [part.from, part.to]);
  insertRows(db, part.tools, part.costs, observed);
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

type ToolWindow = { from: number; to: number; toolCut: number | null };

export function readToolWindow(db: Database) {
  return db
    .query<ToolWindow, []>(
      `SELECT read_from AS "from", read_to AS "to", tool_cut AS toolCut
       FROM experiment_read_window WHERE id = 1`
    )
    .get();
}

export interface SavedToolCuts {
  generation: string;
  from: number;
  to: number;
  toolCut: number;
  hosts: { host: string; observations: (number | null)[] }[];
}

export function readSavedToolCuts(
  db: Database,
  hosts: readonly string[],
  from: number,
  to: number
): SavedToolCuts | null {
  const preparation = surfacePreparation(db, experimentSurface);
  const window = readToolWindow(db);
  const timedThrough = timedCallsThrough(db, preparation?.generation);
  if (
    preparation?.generation == null ||
    window?.toolCut == null ||
    window.toolCut !== preparation.observedAt ||
    timedThrough === null
  )
    return null;
  const { toolCut } = window;
  const start = Math.max(from, window.from, preparation.completeFrom ?? from);
  const end = Math.min(to, window.to, timedThrough, toolCut);
  const observations = db.query<{ observed: number | null }, [string, number, number, number]>(
    `SELECT DISTINCT CASE WHEN s.host IS NULL OR h.observed_at > ?4
                          THEN NULL ELSE h.observed_at END AS observed
     FROM experiment_tool_hours h LEFT JOIN experiment_tool_slices s USING (host, session_id, hour, class)
     WHERE h.host = ?1 AND h.hour >= ?2 AND h.hour < ?3
     UNION
     SELECT NULL FROM experiment_tool_slices s LEFT JOIN experiment_tool_hours h USING (host, session_id, hour, class)
     WHERE s.host = ?1 AND s.hour >= ?2 AND s.hour < ?3 AND h.host IS NULL
     ORDER BY observed`
  );
  const kept = new Set(readKeptHosts(db));
  return {
    generation: preparation.generation,
    from: start,
    to: end,
    toolCut,
    hosts:
      start >= end
        ? []
        : hosts
            .filter((host) => kept.has(host))
            .map((host) => ({
              host,
              observations: [
                ...new Set([
                  toolCut,
                  ...observations
                    .all(host, floorHour(start), end, toolCut)
                    .map(({ observed }) => observed),
                ]),
              ],
            })),
  };
}

const validToolCutSql = `/* experiment:tool-cut */
  SELECT count() AS rows
  FROM events.tool_call_days_at_cut_v1(since = '1970-01-01', until = '1970-01-01',
    hosts = {hosts:Array(String)}, days = [], starts_only = false,
    key_hosts = [], key_sessions = [],
    observed_at = fromUnixTimestamp64Milli({observed:Int64}, 'UTC'))`;
const toolCutCount = z.object({ rows: integer.pipe(z.int().nonnegative()) });

async function requireToolCut(
  store: StoreReader,
  hosts: readonly string[],
  observed: number,
  signal: AbortSignal
) {
  const rows = await collect(
    store(validToolCutSql, { hosts, observed }, decoder("tool cut", toolCutCount), signal)
  );
  if (rows.length !== 1)
    throw new ReplicaCutError("the store did not verify the Experiment tool observation");
}

export async function verifySavedToolCuts(
  store: StoreReader,
  cuts: SavedToolCuts | null,
  signal: AbortSignal
): Promise<ReadonlySet<string> | null> {
  if (cuts === null) return null;
  if (cuts.hosts.length === 0) return new Set();
  try {
    return await withReplicaScope(async () => {
      await proveExperimentToolReplica(store, signal, true);
      const verified = await Promise.all(
        cuts.hosts.map(async ({ host, observations }) => {
          try {
            let oldest = cuts.toolCut;
            for (const observed of observations) {
              if (observed === null) return null;
              oldest = Math.min(oldest, observed);
            }
            await requireToolCut(store, [host], cuts.toolCut, signal);
            if (oldest < cuts.toolCut) await requireToolCut(store, [host], oldest, signal);
            return host;
          } catch {
            signal.throwIfAborted();
            return null;
          }
        })
      );
      await proveExperimentToolReplica(store, signal, true);
      requireReplicaScope();
      return new Set(verified.filter((host) => host !== null));
    })();
  } catch {
    signal.throwIfAborted();
    return null;
  }
}

const cutRefused = (cause: unknown) =>
  cause instanceof StoreResponseError && cause.clickHouseCode === 395;

async function readWithToolReplica<Result>(
  store: StoreReader,
  hosts: readonly string[],
  signal: AbortSignal,
  read: () => Promise<Result>
): Promise<Result> {
  const check = hosts.length > 0 && store.proveReplica !== undefined;
  try {
    if (check) await proveExperimentToolReplica(store, signal);
    const result = await read();
    if (check) await proveExperimentToolReplica(store, signal);
    return result;
  } catch (cause) {
    if (cutRefused(cause))
      throw new ReplicaCutError("the store does not cover the Experiment tool observation", {
        cause,
      });
    throw cause;
  }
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
  const result = await read().then(
    (value) => ({ value, ok: true as const }),
    (cause: unknown) => {
      if (!cutRefused(cause)) throw cause;
      return { cause, ok: false as const };
    }
  );
  refuseCut(await guard.after(signal, { waitForOpenLoads: false }), range);
  const after = await hostLoads(store, hosts, signal);
  const overlapping = hosts.filter((host) => loadOverlaps(before.get(host), after.get(host)));
  if (overlapping.length > 0)
    throw new HostCoverageError(
      overlapping.map((host) => ({ host, status: "open_load" })),
      0,
      range
    );
  if (!result.ok) throw result.cause;
  return result.value;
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

const keepWindow = (writer: Database, from: number, to: number, observed: number) =>
  writer.run(
    `INSERT INTO experiment_read_window (id, read_from, read_to, tool_cut) VALUES (1, ?1, ?2, ?3)
     ON CONFLICT (id) DO UPDATE SET read_from = ?1, read_to = ?2, tool_cut = ?3`,
    [from, to, observed]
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
        const keptWindow = readToolWindow(db);
        const keptCut = keptWindow?.toolCut ?? null;
        let plan =
          hosts.length === 0
            ? { fresh: true as const, from: cut.from }
            : planRead(
                cut,
                last,
                !resetCheckpoint &&
                  keptCut !== null &&
                  keptCut === last?.observedAt &&
                  timedCallsThrough(db, last?.generation) !== null &&
                  hosts.join("\n") === kept.join("\n"),
                keptWindow
              );
        if (!plan.fresh && keptCut !== null) {
          const retained = db
            .query<{ oldest: number | null; unknown: number }, [number, number, number]>(
              `SELECT min(observed_at) AS oldest,
                 count(*) FILTER (WHERE observed_at IS NULL OR observed_at > ?3) AS unknown
               FROM experiment_tool_hours WHERE hour >= ?1 AND hour < ?2`
            )
            .get(windowStart, cut.to, keptCut);
          if (retained && retained.unknown > 0) {
            plan = planRead(cut, last, false, keptWindow);
          } else {
            try {
              if (store.proveReplica) await proveExperimentToolReplica(store, signal);
              await requireToolCut(store, hosts, keptCut, signal);
              if (retained?.oldest != null && retained.oldest < keptCut)
                await requireToolCut(store, hosts, retained.oldest, signal);
            } catch (cause) {
              if (!cutRefused(cause)) throw cause;
              plan = planRead(cut, last, false, keptWindow);
            }
          }
        }
        const dropOld = (writer: Database) => {
          for (const table of callTables)
            writer.run(`DELETE FROM ${table} WHERE hour < ?`, [windowStart]);
        };
        if (plan.fresh) {
          const { from } = plan;
          const part = await readWithToolReplica(store, hosts, signal, () =>
            atCut(store, loadWait, hosts, range(from), signal, () =>
              readPart(store, hosts, from, cut.to, observed, signal)
            )
          );
          const write: WriteGeneration = (writer, generation) => {
            for (const table of callTables) writer.run(`DELETE FROM ${table}`);
            writer.run("DELETE FROM experiment_held_call_hosts");
            writer.run("DELETE FROM experiment_read_hosts");
            const host = writer.query("INSERT INTO experiment_read_hosts (host) VALUES (?)");
            for (const name of hosts) host.run(name);
            writePart(writer, part, observed);
            keepWindow(writer, windowStart, cut.to, observed);
            keepCallSnapshot(writer, generation, cut.to);
            prove(writer, generation, from);
            return undefined;
          };
          return { write, completeFrom: from, invalidates: true, replacesHistory: true };
        }
        const keptDays = db.query<{ day: number }, [string, string, number]>(
          `SELECT DISTINCT hour / ${dayMs} * ${dayMs} AS day FROM experiment_tool_hours
           WHERE host = ? AND session_id = ? AND hour >= ? ORDER BY day`
        );
        const { since } = plan;
        const { changes, read, tail } = await readWithToolReplica(store, hosts, signal, () =>
          atCut(store, loadWait, hosts, range(windowStart), signal, async () => {
            const changes = changedDays(
              await collect(
                store(
                  changesSql,
                  { hosts, since, observed },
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
            const tail =
              keptWindow && cut.to > keptWindow.to
                ? await readPart(
                    store,
                    hosts,
                    Math.max(windowStart, floorHour(keptWindow.to)),
                    cut.to,
                    observed,
                    signal
                  )
                : null;
            if (tail === null && changes.every(({ days }) => days.length === 0))
              await requireToolCut(store, hosts, observed, signal);
            return { changes, read, tail };
          })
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
          insertRows(writer, read.tools, read.costs, observed);
          if (tail !== null) writePart(writer, tail, observed);
          keepWindow(writer, windowStart, cut.to, observed);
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
        if (readToolWindow(db)?.toolCut !== observed || last?.observedAt !== observed) return null;
        const range = { from, to, observedAt: observed };
        const { part, unavailable } = await withReplicaScope(async () => {
          if (hosts.length > 0) await store.proveReplica?.(signal);
          const part = await readWithToolReplica(store, hosts, signal, () =>
            atCut(store, loadWait, hosts, range, signal, () =>
              readPart(store, hosts, from, to, observed, signal)
            )
          );
          if (hosts.length > 0) await store.proveReplica?.(signal);
          return { part, unavailable: unavailableReplicaStatus() };
        }, "experimentHistory")();
        const write: WriteGeneration = (writer) => {
          writePart(writer, part, observed);
          if (last && unavailable.length === 0)
            publishExperimentHostProof(writer, last, last, hosts, range);
          return undefined;
        };
        const completeFrom = from <= cut.from ? null : from;
        const proof =
          hosts.length === 0 ? "committed" : store.proveReplica ? { unavailable } : undefined;
        return { write, completeFrom, proof };
      },
    },
  ];
}
