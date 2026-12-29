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
 * The Experiment surface keeps, for each session of a host with experiment members, its tool time
 * by the pipeline's class of tool call and its model cost, per UTC hour. A refresh reads again
 * from the start of the day before its last read, because the pipeline's tool-call view selects
 * whole days and a call is recorded when it ends; older hours stay as they were read. A first
 * read takes the newest two days, and the writer's wait fills the rest of the window one older
 * day at a time.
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
 * A view row holds a call's time inside one UTC day (`seconds`); a call that crosses midnight
 * continues on the next day's row from its start. So a row runs from the later of its start and
 * its day's start, for its `seconds`. A call counts once if its original start is inside the window.
 */
export const toolHoursSql = `/* experiment:tools */
  WITH calls AS (
    SELECT host, session_id, class, started,
      greatest(toUnixTimestamp64Milli(started_at), toInt64(toUnixTimestamp(toDateTime(day, 'UTC'))) * 1000) AS s,
      least(s + toInt64(round(seconds * 1000)), {to:Int64}) AS e
    FROM events.tool_call_days_scoped(since = {since:String}, until = {until:String},
      hosts = {hosts:Array(String)}, days = [], starts_only = false)
  )
  SELECT host, session_id AS sessionId, class, h AS hour,
    toInt64(sum(least(e, h + ${hourMs}) - greatest(s, h, {from:Int64}))) AS ms,
    toUInt32(countIf(started = 1 AND s >= greatest(h, {from:Int64}))) AS calls
  FROM calls
  ARRAY JOIN range(intDiv(greatest(s, {from:Int64}), ${hourMs}) * ${hourMs}, e, ${hourMs}) AS h
  WHERE e > s AND e > {from:Int64}
  GROUP BY host, session_id, class, h`;

/** Each session's model cost from `{from}` to `{to}` by UTC hour, and its calls with no price. */
export const costHoursSql = `/* experiment:cost */
  SELECT host, session_id AS sessionId, intDiv(toUnixTimestamp64Milli(ts), ${hourMs}) * ${hourMs} AS hour,
    sum(ifNull(cost_usd, 0)) AS usd, toUInt32(countIf(cost_usd IS NULL)) AS unpriced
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
  for (const table of ["experiment_tool_hours", "experiment_cost_hours"])
    db.run(`DELETE FROM ${table} WHERE hour >= ? AND hour < ?`, [part.from, part.to]);
  const tool = db.query(
    "INSERT INTO experiment_tool_hours (host, session_id, hour, class, ms, calls) VALUES (?, ?, ?, ?, ?, ?)"
  );
  for (const row of part.tools)
    tool.run(row.host, row.sessionId, row.hour, row.class, row.ms, row.calls);
  const cost = db.query(
    "INSERT INTO experiment_cost_hours (host, session_id, hour, usd, unpriced) VALUES (?, ?, ?, ?, ?)"
  );
  for (const row of part.costs) cost.run(row.host, row.sessionId, row.hour, row.usd, row.unpriced);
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
        const plan = planRead(cut, last, hosts.join("\n") === kept.join("\n"));
        const part = await readPart(store, hosts, plan.from, cut.to, signal);
        const write: WriteGeneration = (writer) => {
          if (plan.fresh) {
            writer.run("DELETE FROM experiment_tool_hours");
            writer.run("DELETE FROM experiment_cost_hours");
            writer.run("DELETE FROM experiment_read_hosts");
            const host = writer.query("INSERT INTO experiment_read_hosts (host) VALUES (?)");
            for (const name of hosts) host.run(name);
          }
          const windowStart = floorHour(cut.from);
          writer.run("DELETE FROM experiment_tool_hours WHERE hour < ?", [windowStart]);
          writer.run("DELETE FROM experiment_cost_hours WHERE hour < ?", [windowStart]);
          writePart(writer, part);
          return undefined;
        };
        return plan.fresh ? { write, completeFrom: plan.from, invalidates: true } : write;
      },
      // One UTC day before the checkpoint, for the hosts the kept rows were read for.
      async prepareHistory(cut, signal, { db, last }) {
        const to = last?.completeFrom ?? null;
        if (to === null) return null;
        const from = Math.max(floorHour(cut.from), floorDay(to - 1));
        if (from >= to) return null;
        const part = await readPart(
          store,
          readHosts(db, "experiment_read_hosts"),
          from,
          to,
          signal
        );
        const write: WriteGeneration = (writer) => {
          writePart(writer, part);
          return undefined;
        };
        return from <= cut.from ? write : { write, completeFrom: from };
      },
    },
  ];
}
