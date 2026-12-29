import type { Database } from "bun:sqlite";
import { z } from "zod";
import type {
  Migration,
  PartialWrite,
  RefreshStep,
  SurfaceStepContext,
  WriteGeneration,
} from "../../model";
import type { Params, StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";

/**
 * The Experiment surface keeps UTC-hour totals and the timed facts that make partial hours exact.
 * It rereads from the day before its last read because the pipeline's tool-call view selects
 * whole days and a call is recorded when it ends. A first read takes the newest two days, then
 * the writer's wait fills the rest of the window one older day at a time.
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
type ToolRow = z.output<typeof toolRow>;
type CostRow = z.output<typeof costRow>;

function decoder<S extends z.ZodType>(name: string, schema: S) {
  return (raw: unknown): z.output<S> => {
    const parsed = schema.safeParse(raw);
    if (!parsed.success)
      throw new Error(`The activity store returned an invalid Experiment ${name} row.`);
    return parsed.data;
  };
}

/** `YYYY-MM-DD HH:MM:SS` in UTC: the view's day parameters. */
const viewTime = (ms: number) => new Date(ms).toISOString().slice(0, 19).replace("T", " ");

/**
 * Each session's tool time from `{from}` to `{to}`, split by UTC hour and by the pipeline's class.
 * The source has one interval per UTC day of a call. `started` is one only on its starting day.
 * Each hourly tuple holds clipped start and end offsets and whether the call starts in this hour.
 */
export const toolHoursSql = `/* experiment:tools */
  WITH calls AS (
    SELECT host, session_id, class, started,
      toUnixTimestamp64Milli(started_at) AS started_ms,
      greatest(started_ms, {from:Int64}) AS s,
      least(toUnixTimestamp64Milli(ended_at), {to:Int64}) AS e
    FROM events.tool_call_days_scoped(since = {since:String}, until = {until:String},
      hosts = {hosts:Array(String)}, days = [], starts_only = false)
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

/** Each session's model cost by UTC hour, with each call's time offset and nullable price. */
export const costHoursSql = `/* experiment:cost */
  WITH toUnixTimestamp64Milli(ts) AS at, intDiv(at, ${hourMs}) * ${hourMs} AS bucket
  SELECT host, session_id AS sessionId, bucket AS hour,
    sum(ifNull(cost_usd, 0)) AS usd, toUInt32(countIf(cost_usd IS NULL)) AS unpriced,
    groupArray(tuple(toUInt32(at - bucket), cost_usd)) AS points
  FROM usage
  WHERE host IN {hosts:Array(String)}
    AND ts >= fromUnixTimestamp64Milli({from:Int64}) AND ts < fromUnixTimestamp64Milli({to:Int64})
  GROUP BY host, session_id, hour`;

interface Part {
  from: number;
  to: number;
  tools: ToolRow[];
  costs: CostRow[];
}

const hostLoadsSql = `/* experiment:host-loads */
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
  signal: AbortSignal
): Promise<Part> {
  const tools: ToolRow[] = [];
  const costs: CostRow[] = [];
  // The view reads every host when `hosts` is empty, so no host means no read.
  if (hosts.length === 0 || from >= to) return { from, to, tools, costs };
  const params: Params = { hosts, from, to, since: viewTime(from), until: viewTime(to - 1) };
  await Promise.all([
    (async () => {
      for await (const row of store(
        toolHoursSql,
        params,
        decoder("tool hour", toolRow),
        signal,
        executionSeconds
      ))
        tools.push(row);
    })(),
    (async () => {
      for await (const row of store(
        costHoursSql,
        params,
        decoder("cost hour", costRow),
        signal,
        executionSeconds
      ))
        costs.push(row);
    })(),
  ]);
  return { from, to, tools, costs };
}

/** Replaces the hours from the part's start to its end with the part's rows. */
function writePart(db: Database, part: Part) {
  for (const table of callTables)
    db.run(`DELETE FROM ${table} WHERE hour >= ? AND hour < ?`, [part.from, part.to]);
  const tool = db.query(
    "INSERT INTO experiment_tool_hours (host, session_id, hour, class, ms, calls) VALUES (?, ?, ?, ?, ?, ?)"
  );
  const slices = db.query("INSERT INTO experiment_tool_slices VALUES (?, ?, ?, ?, ?)");
  for (const row of part.tools) {
    tool.run(row.host, row.sessionId, row.hour, row.class, row.ms, row.calls);
    slices.run(row.host, row.sessionId, row.hour, row.class, JSON.stringify(row.slices));
  }
  const cost = db.query(
    "INSERT INTO experiment_cost_hours (host, session_id, hour, usd, unpriced) VALUES (?, ?, ?, ?, ?)"
  );
  const points = db.query("INSERT INTO experiment_cost_points VALUES (?, ?, ?, ?)");
  for (const row of part.costs) {
    // A negative point makes the whole hour unknown even when other points offset it.
    const usd = row.points.some(([, price]) => price !== null && price < 0) ? -1 : row.usd;
    cost.run(row.host, row.sessionId, row.hour, usd, row.unpriced);
    points.run(row.host, row.sessionId, row.hour, JSON.stringify(row.points));
  }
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

function readHosts(db: Database, table: "experiment_memberships" | "experiment_read_hosts") {
  return db
    .query<{ host: string }, []>(`SELECT DISTINCT host FROM ${table} ORDER BY host`)
    .all()
    .map(({ host }) => host);
}

const floorHour = (ms: number) => Math.floor(ms / hourMs) * hourMs;
const floorDay = (ms: number) => Math.floor(ms / dayMs) * dayMs;

/** Where a refresh's read starts, and whether it replaces every kept hour. */
export function planRead(
  cut: Pick<ReadCut, "from" | "to">,
  last: SurfaceStepContext["last"],
  sameHosts: boolean
): { from: number; fresh: boolean } {
  const windowStart = floorHour(cut.from);
  const observed = last?.generation != null ? (last.observedAt ?? null) : null;
  if (observed !== null && sameHosts && cut.to - observed <= freshAfterMs)
    return { from: Math.max(windowStart, floorDay(observed) - dayMs), fresh: false };
  return { from: Math.max(windowStart, floorDay(cut.to) - dayMs), fresh: true };
}

export function refresh(store: StoreReader): readonly RefreshStep[] {
  return [
    {
      surface: experimentSurface,
      async prepare(cut, signal, { db, last }): Promise<WriteGeneration | PartialWrite> {
        // The memberships of the last published generation: the hosts change rarely, and a new
        // host is read from the newest days again.
        const hosts = readHosts(db, "experiment_memberships");
        const kept = readHosts(db, "experiment_read_hosts");
        const before = await hostLoads(store, hosts, signal);
        const settled = hosts.filter((host) => before.get(host)?.open !== 1);
        const hasCallTimes = timedCallsThrough(db, last?.generation) !== null;
        const plan = planRead(cut, last, hasCallTimes && settled.join("\n") === kept.join("\n"));
        const part = await readPart(store, settled, plan.from, cut.to, signal);
        const after = await hostLoads(store, settled, signal);
        const held = new Set(
          hosts.filter((host) => loadOverlaps(before.get(host), after.get(host)))
        );
        const read = new Set(hosts.filter((host) => !held.has(host)));
        part.tools = part.tools.filter((row) => read.has(row.host));
        part.costs = part.costs.filter((row) => read.has(row.host));
        const write: WriteGeneration = (writer, generation) => {
          if (plan.fresh) for (const table of callTables) writer.run(`DELETE FROM ${table}`);
          writer.run("DELETE FROM experiment_read_hosts");
          writer.run("DELETE FROM experiment_held_call_hosts");
          const readHost = writer.query("INSERT INTO experiment_read_hosts (host) VALUES (?)");
          const heldHost = writer.query("INSERT INTO experiment_held_call_hosts (host) VALUES (?)");
          for (const host of read) readHost.run(host);
          for (const host of held) heldHost.run(host);
          const windowStart = floorHour(cut.from);
          for (const table of callTables)
            writer.run(`DELETE FROM ${table} WHERE hour < ?`, [windowStart]);
          writePart(writer, part);
          writer.run("DELETE FROM experiment_call_snapshot");
          writer.run("INSERT INTO experiment_call_snapshot VALUES (?, ?)", [generation, cut.to]);
          return undefined;
        };
        return plan.fresh ? { write, completeFrom: plan.from, invalidates: true } : write;
      },
      // One UTC day before the checkpoint, for the hosts the kept rows were read for.
      async prepareHistory(cut, signal, { db, last }) {
        const to = last?.completeFrom ?? null;
        if (to === null || timedCallsThrough(db, last?.generation) === null) return null;
        const from = Math.max(floorHour(cut.from), floorDay(to - 1));
        if (from >= to) return null;
        const hosts = readHosts(db, "experiment_read_hosts");
        const before = await hostLoads(store, hosts, signal);
        if (hosts.some((host) => before.get(host)?.open === 1)) return null;
        const part = await readPart(store, hosts, from, to, signal);
        const after = await hostLoads(store, hosts, signal);
        if (hosts.some((host) => loadOverlaps(before.get(host), after.get(host)))) return null;
        const write: WriteGeneration = (writer) => {
          writePart(writer, part);
          return undefined;
        };
        return from <= cut.from ? write : { write, completeFrom: from };
      },
    },
  ];
}
