import type { Database } from "bun:sqlite";
import type { Migration, PartialWrite, SurfaceStepContext, WriteGeneration } from "../../model";
import { belongingPeriods } from "../../model/session-spans";
import type { HistoryWrite } from "../../model/surface-steps";
import { createSources } from "../../sources";
import type { StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import {
  type AgentWorkSession,
  agentWorkPartMs,
  agentWorkQuarterMs,
  readAgentWorkQuarterKeys,
  sessionKey,
} from "./source";
import {
  type AgentWorkPartData,
  completeCut,
  indexKeys,
  prepareAgentWorkPart,
  prepareAgentWorkRevisions,
  publishAgentWorkParts,
  sessionHosts,
} from "./storage";
import { writeSummaryCells } from "./summary-cells";
import {
  readAgentWorkChangedLaunches,
  readAgentWorkChangeParts,
  readAgentWorkExpiredReplays,
  readAgentWorkNativeParts,
  readAgentWorkResets,
} from "./warm-source";

export const agentWorkSurface = "agent-work";
const minimumWriteMs = 8_000;
const newestQuarterReadMarginMs = 12_000;
const sixHourCaptureAllowanceMs = 100_000;
const repairBatchSize = 256;
type Window = { from: number; to: number };
type Part = Window & { start: number };
type PreparedPart = AgentWorkPartData & {
  range: Window;
  prepareMs: number;
};
type PreparedRepair = AgentWorkPartData & { sessions: Sessions; ranges: readonly Window[] };
type SavedFill = {
  generation: string;
  observedAt: number;
  from: number;
  to: number;
  writeMs: number;
};
type Sessions = Map<string, AgentWorkSession>;

export const agentWorkFillMigration: Migration = {
  id: "agent-work.011",
  sql: `CREATE TABLE agent_work_fill_state (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1), generation_id TEXT NOT NULL,
    observed_at INTEGER NOT NULL, retention_from INTEGER NOT NULL, complete_to INTEGER NOT NULL,
    prepare_ms INTEGER NOT NULL, write_ms INTEGER NOT NULL, prepared_parts TEXT NOT NULL
  ) STRICT;
  CREATE TABLE agent_work_fill_parts (
    part_at INTEGER PRIMARY KEY, from_at INTEGER NOT NULL, to_at INTEGER NOT NULL CHECK (to_at > from_at)
  ) STRICT;
  CREATE TABLE agent_work_fill_sessions (
    host TEXT NOT NULL, session_id TEXT NOT NULL, PRIMARY KEY (host, session_id)
  ) WITHOUT ROWID, STRICT;`,
};

export const agentWorkRepairsMigration: Migration = {
  id: "agent-work.013",
  sql: `CREATE TABLE agent_work_pending_sessions (
    host TEXT NOT NULL, session_id TEXT NOT NULL, PRIMARY KEY (host, session_id)
  ) WITHOUT ROWID, STRICT;
  CREATE TABLE agent_work_repair_state (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1), generation_id TEXT NOT NULL,
    version INTEGER NOT NULL CHECK (version >= 0)
  ) STRICT;`,
};

const validPart = `part_at % ${agentWorkPartMs} = 0
  AND from_at >= part_at AND to_at <= part_at + ${agentWorkPartMs}
  AND from_at % ${agentWorkQuarterMs} = 0 AND to_at % ${agentWorkQuarterMs} = 0`;

/** Reports pending keys or a real gap in this published generation's retained window. */
export function hasAgentWorkRepairs(db: Database, generation: string) {
  return (
    db
      .query(`SELECT 1 FROM agent_work_repair_state r
    JOIN agent_work_fill_state f USING (generation_id)
    WHERE r.generation_id = ? AND (
      EXISTS (SELECT 1 FROM agent_work_pending_sessions)
      OR f.complete_to - f.retention_from > (
        SELECT coalesce(sum(min(to_at, f.complete_to) - max(from_at, f.retention_from)), 0)
        FROM agent_work_fill_parts
        WHERE ${validPart} AND from_at < f.complete_to AND to_at > f.retention_from
      )
    )`)
      .get(generation) !== null
  );
}

function pendingRepairs(db: Database): Sessions {
  return indexKeys(
    db
      .query<{ host: string; session: string }, []>(`
      SELECT host, session_id AS session FROM agent_work_pending_sessions ORDER BY host, session_id
    `)
      .all()
      .map(({ host, session }) => [host, session])
  );
}

function pendingRepairVersion(db: Database, generation: string) {
  return (
    db
      .query<{ version: number }, [string]>(`
    SELECT version FROM agent_work_repair_state WHERE generation_id = ?
  `)
      .get(generation)?.version ?? null
  );
}

function floorPart(at: number) {
  return Math.floor(at / agentWorkPartMs) * agentWorkPartMs;
}

function savedFill(db: Database) {
  return db
    .query<SavedFill, []>(`SELECT f.generation_id AS generation, f.observed_at AS observedAt,
    f.retention_from AS "from", f.complete_to AS "to", f.write_ms AS writeMs
    FROM agent_work_fill_state f JOIN agent_work_generation a
      ON a.id = f.generation_id AND a.buckets_id = a.id AND a.launch_roles_id = a.id`)
    .get();
}

function coveredParts(db: Database) {
  return db
    .query<Part, []>(`SELECT part_at AS start, from_at AS "from", to_at AS "to"
    FROM agent_work_fill_parts
    WHERE ${validPart}
    ORDER BY part_at`)
    .all();
}

function uncoveredRanges(covered: readonly Part[], { from: start, to }: Window) {
  const gaps: Window[] = [];
  let from = start;
  for (const part of covered) {
    if (part.to <= from) continue;
    if (part.from >= to) break;
    if (part.from > from) gaps.push({ from, to: part.from });
    from = Math.max(from, part.to);
  }
  if (from < to) gaps.push({ from, to });
  return gaps;
}

/** Returns the available bounds and uncovered ranges for a stamped fill. */
export function readAgentWorkFillCoverage(db: Database, generation: string, window: Window) {
  const fill = savedFill(db);
  if (fill?.generation !== generation) return null;
  const covered = coveredParts(db);
  const gaps = uncoveredRanges(covered, {
    from: Math.max(window.from, fill.from),
    to: Math.min(window.to, fill.to),
  });
  const bounds = { from: covered[0]?.from ?? fill.to, to: covered.at(-1)?.to ?? fill.to };
  return { bounds, gaps };
}

function savedSessions(db: Database): Sessions {
  return indexKeys(
    db
      .query<{ host: string; session: string }, []>(
        "SELECT host, session_id AS session FROM agent_work_fill_sessions"
      )
      .all()
      .map(({ host, session }) => [host, session])
  );
}

function issuePeriodChanges(db: Database, generation: string) {
  const fresh = belongingPeriods(
    db,
    generation,
    "SELECT m.* FROM memberships m JOIN issues i USING (issue_key)",
    "issue"
  );
  return db
    .query<{ host: string; session: string }, []>(`WITH
    old AS MATERIALIZED (SELECT scope_id AS issue_key, host, session_id, from_at, to_at
      FROM agent_work_summary_periods WHERE scope_kind = 'issue'),
    fresh AS MATERIALIZED (SELECT issue_key, host, session_id, from_at, to_at FROM (${fresh})),
    removed AS (SELECT * FROM old EXCEPT SELECT * FROM fresh),
    added AS (SELECT * FROM fresh EXCEPT SELECT * FROM old)
    SELECT host, session_id AS session FROM removed UNION SELECT host, session_id FROM added`)
    .all();
}

async function observeRevisions(
  store: StoreReader,
  db: Database,
  cut: ReturnType<typeof completeCut>,
  previous: SavedFill,
  sessions: Sessions,
  oldSessions: Sessions,
  added: AgentWorkSession[],
  removed: AgentWorkSession[],
  sourceParts: readonly Part[],
  covered: ReadonlyMap<number, Part>,
  signal: AbortSignal
) {
  const revisionCut = { ...cut, previous: previous.observedAt, previousTo: cut.to };
  const retainedCut = { ...revisionCut, to: Math.min(previous.to, cut.to) };
  const changed = indexKeys(removed);
  const children = new Map<string, AgentWorkSession>();
  const mark = (host: string, sessionId: string) => {
    const key = sessionKey(host, sessionId);
    const pair = sessions.get(key) ?? oldSessions.get(key);
    if (pair) changed.set(key, pair);
  };
  function wasCovered(at: number) {
    const part = covered.get(floorPart(at));
    return part !== undefined && part.from <= at && at < part.to;
  }
  const parentLaunches = db.query<{ at: number }, [string, string, number, number]>(`
    SELECT started_at AS at FROM agent_work_launches
    WHERE host = ?1 AND session_id = ?2 AND started_at >= ?3 AND started_at < ?4
  `);
  const laterReplays = db.query<{ at: number }, [string, string, number, number]>(`
    SELECT bucket_at AS at FROM agent_work_deliveries
    WHERE host = ?1 AND session_id = ?2 AND bucket_at >= ?3 AND bucket_at < ?4
    UNION SELECT bucket_at AS at FROM agent_work_activity
    WHERE host = ?1 AND session_id = ?2 AND bucket_at >= ?3 AND bucket_at < ?4 AND kind = 'compaction'
  `);

  for await (const { host, sessionId, partAt } of readAgentWorkNativeParts(
    store,
    retainedCut,
    added,
    signal
  )) {
    if (wasCovered(partAt)) mark(host, sessionId);
  }

  if (previous.observedAt < cut.observedAt) {
    const changesSince = createSources({}, store).changedSessions;
    if (!changesSince) throw new Error("The Agent work source has no observation reader.");
    const native = new Map<string, AgentWorkSession>();
    for await (const { host, sessionId } of changesSince(revisionCut, signal)) {
      const key = sessionKey(host, sessionId);
      if (sessions.has(key)) native.set(key, [host, sessionId]);
      children.set(key, [host, sessionId]);
    }
    const hosts = new Set([...sessions.values(), ...oldSessions.values()].map(([host]) => host));
    for await (const { host, sessionId } of readAgentWorkResets(
      store,
      revisionCut,
      [...hosts],
      signal
    )) {
      mark(host, sessionId);
      children.set(sessionKey(host, sessionId), [host, sessionId]);
    }
    for await (const {
      host,
      sessionId,
      earliestAt,
      replayTouched,
      launchEvidenceTouched,
    } of readAgentWorkChangeParts(store, retainedCut, [...native.values()], signal)) {
      if (
        earliestAt !== null &&
        (wasCovered(earliestAt) ||
          (replayTouched &&
            laterReplays
              .all(host, sessionId, earliestAt, retainedCut.to)
              .some(({ at }) => wasCovered(at))))
      )
        mark(host, sessionId);
      if (
        launchEvidenceTouched &&
        parentLaunches
          .all(host, sessionId, retainedCut.from, retainedCut.to)
          .some(({ at }) => wasCovered(at))
      )
        mark(host, sessionId);
    }
  }

  const existingParents = db.query<{ parent: string; at: number }, [string, string]>(
    "SELECT session_id AS parent, started_at AS at FROM agent_work_launches WHERE host = ? AND child_session = ?"
  );
  for (const [host, child] of children.values())
    for (const { parent, at } of existingParents.all(host, child))
      if (wasCovered(at)) mark(host, parent);
  for await (const { host, sessionId, at } of readAgentWorkChangedLaunches(
    store,
    retainedCut,
    [...children.values()],
    signal
  ))
    if (wasCovered(at) && sessions.has(sessionKey(host, sessionId))) mark(host, sessionId);

  if (previous.from < cut.from) {
    const retired = db
      .query<{ host: string; session: string }, [number, number]>(`
        SELECT host, session_id AS session FROM agent_work_deliveries WHERE bucket_at >= ?1 AND bucket_at < ?2
        UNION SELECT host, session_id FROM agent_work_activity
        WHERE bucket_at >= ?1 AND bucket_at < ?2 AND kind = 'compaction'`)
      .all(previous.from, cut.from);
    const candidates = indexKeys(
      retired.flatMap(({ host, session }) => {
        const pair = sessions.get(sessionKey(host, session));
        return pair ? [pair] : [];
      })
    );
    const retiredWindow = { from: previous.from, to: cut.from };
    if (uncoveredRanges(sourceParts, retiredWindow).length > 0) {
      for await (const pair of readAgentWorkQuarterKeys(
        store,
        { ...revisionCut, ...retiredWindow, observedAt: previous.observedAt },
        [...sessions.values()],
        signal
      ))
        candidates.set(sessionKey(...pair), pair);
    }
    for await (const { host, sessionId } of readAgentWorkExpiredReplays(
      store,
      revisionCut,
      [...candidates.values()],
      previous.from,
      signal
    ))
      mark(host, sessionId);
  }
  return changed;
}

function* newestRanges(gaps: readonly Window[], hours = 1): Generator<Window> {
  for (const gap of gaps.toReversed()) {
    for (let to = gap.to; to > gap.from; ) {
      const from = Math.max(floorPart(to - 1) - (hours - 1) * agentWorkPartMs, gap.from);
      yield { from, to };
      to = from;
    }
  }
}

function addCoverage(covered: Map<number, Part>, range: Window) {
  for (const hour of newestRanges([range])) {
    const start = floorPart(hour.from);
    const old = covered.get(start);
    if (old && old.to >= hour.from && hour.to >= old.from) {
      covered.set(start, {
        start,
        from: Math.min(old.from, hour.from),
        to: Math.max(old.to, hour.to),
      });
    } else if (!old || hour.to > old.to) {
      covered.set(start, { start, ...hour });
    }
  }
}

function preparationBudget(budgetEndsAt: number, signal: AbortSignal, lastWriteMs: number) {
  const now = Date.now();
  const available = budgetEndsAt - now;
  if (available <= 1) return null;
  const writeReserve = Math.min(
    available - 1,
    Math.max(minimumWriteMs, Math.ceil(lastWriteMs * 1.25 + 500))
  );
  const until = budgetEndsAt - writeReserve;
  const reserve = AbortSignal.timeout(until - now);
  return { until, reserve, signal, readSignal: AbortSignal.any([signal, reserve]) };
}

type PreparationBudget = NonNullable<ReturnType<typeof preparationBudget>>;

async function prepareWithinBudget(
  budget: PreparationBudget,
  expectedMs: number,
  collect: () => Promise<AgentWorkPartData>
) {
  const started = Date.now();
  if (budget.reserve.aborted || budget.until - started <= expectedMs) return null;
  try {
    const rows = await collect();
    budget.signal.throwIfAborted();
    if (Date.now() >= budget.until) return null;
    return { ...rows, prepareMs: Math.max(0, Date.now() - started) };
  } catch (failure) {
    budget.signal.throwIfAborted();
    if (budget.reserve.aborted && failure === budget.reserve.reason) return null;
    throw failure;
  }
}

async function preparePendingRepairs(
  store: StoreReader,
  cut: ReadCut,
  covered: Iterable<Part>,
  pending: Sessions,
  sessions: Sessions,
  hosts: ReadonlyMap<string, string[]>,
  budget: PreparationBudget
): Promise<PreparedRepair | null> {
  if (pending.size === 0) return null;
  const batch = new Map([...pending].slice(0, repairBatchSize));
  const ranges: Window[] = [];
  for (const part of [...covered].sort((a, b) => a.start - b.start)) {
    const tail = ranges.at(-1);
    if (tail && tail.to === part.from) tail.to = part.to;
    else ranges.push({ from: part.from, to: part.to });
  }
  const rows = await prepareWithinBudget(budget, 0, () =>
    prepareAgentWorkRevisions(store, cut, ranges, batch, sessions, hosts, budget.readSignal)
  );
  return rows ? { ...rows, sessions: batch, ranges } : null;
}

function summaryGeneration(db: Database) {
  return (
    db
      .query<{ generation: string }, []>(
        "SELECT generation_id AS generation FROM agent_work_summary_cell_state"
      )
      .get()?.generation ?? null
  );
}

function publishPreparedParts({
  closed,
  previous,
  version,
  checkpoint,
  sourceParts,
  covered,
  prepared,
  repair,
  hosts,
  summaryState,
  prepareMs,
  foreground,
}: {
  closed: ReturnType<typeof completeCut>;
  previous: SavedFill | null;
  version: number | null;
  checkpoint: number | null | undefined;
  sourceParts: readonly Part[];
  covered: ReadonlyMap<number, Part>;
  prepared: readonly PreparedPart[];
  repair: PreparedRepair | null;
  hosts: ReadonlyMap<string, string[]>;
  summaryState: string | null;
  prepareMs: number;
  foreground?: {
    replaceRoster: boolean;
    added: AgentWorkSession[];
    removed: AgentWorkSession[];
    attribution: Sessions;
    pending: Sessions;
    previousCore: string | null;
  };
}) {
  const parts = [...covered.values()].sort((a, b) => a.start - b.start);
  let completeFrom = closed.to;
  for (const part of parts.toReversed()) {
    if (part.to !== completeFrom) break;
    completeFrom = part.from;
  }
  const envelope = { from: parts[0]?.from ?? closed.to, to: parts.at(-1)?.to ?? closed.to };
  const replacements = prepared.map(({ range }) => range);
  const newlyCovered = replacements.filter(
    ({ from, to }) => !sourceParts.some((source) => source.from <= from && source.to >= to)
  );
  const repaired = [...(repair?.sessions.values() ?? [])];
  const ranges = repaired.flatMap((session) =>
    (repair?.ranges ?? []).map(({ from, to }) => [...session, from, to] as const)
  );
  const stableHistoryWrite =
    !foreground &&
    (repair !== null ||
      checkpoint === null ||
      (checkpoint !== undefined && completeFrom > closed.from && completeFrom >= checkpoint));
  const priorCore = foreground ? foreground.previousCore : previous?.generation;
  const reconcile = summaryState !== null && priorCore !== summaryState;
  const write: WriteGeneration = (writer, id) => {
    const started = performance.now();
    const current = savedFill(writer);
    const currentVersion = current ? pendingRepairVersion(writer, current.generation) : null;
    if (current?.generation !== previous?.generation || currentVersion !== version)
      throw new Error("The Agent work checkpoint changed during preparation.");
    if (parts.length > 0) {
      const attributed = [...(foreground?.attribution.values() ?? []), ...repaired];
      if (reconcile)
        for (const { host, session } of issuePeriodChanges(writer, id))
          attributed.push([host, session]);
      const changed = indexKeys(attributed);
      for (const [key] of foreground?.pending ?? [])
        if (!repair?.sessions.has(key)) changed.delete(key);
      const peerChanges = new Set(repaired.map(([, session]) => session));
      for (const pair of foreground?.added ?? [])
        if (!foreground?.pending.has(sessionKey(...pair))) peerChanges.add(pair[1]);
      publishAgentWorkParts(
        writer,
        id,
        {
          from: closed.from,
          replacements,
          newlyCovered,
          sessions: [...changed.values()],
          facts: ranges,
          launches: ranges,
          children: [],
          peerChanges,
        },
        [...prepared.flatMap(({ chunks }) => chunks), ...(repair?.chunks ?? [])],
        hosts
      );
    }
    if (foreground || prepared.length > 0) {
      writer.run("DELETE FROM agent_work_fill_parts");
      const savePart = writer.query("INSERT INTO agent_work_fill_parts VALUES (?, ?, ?)");
      for (const { start, from, to } of parts) savePart.run(start, from, to);
      writer.run("DELETE FROM agent_work_generation");
      writer.run(
        `INSERT INTO agent_work_generation (id,buckets_id,complete_from,complete_to,launch_roles_id)
        VALUES (?1,?1,?2,?3,?1)`,
        [id, completeFrom, closed.to]
      );
    }
    if (foreground) {
      if (foreground.replaceRoster) writer.run("DELETE FROM agent_work_fill_sessions");
      const eraseSession = writer.query(
        "DELETE FROM agent_work_fill_sessions WHERE host = ? AND session_id = ?"
      );
      for (const pair of foreground.removed) eraseSession.run(...pair);
      const saveSession = writer.query("INSERT INTO agent_work_fill_sessions VALUES (?, ?)");
      for (const pair of foreground.added) saveSession.run(...pair);
      if (foreground.replaceRoster) writer.run("DELETE FROM agent_work_pending_sessions");
      const queue = writer.query("INSERT OR IGNORE INTO agent_work_pending_sessions VALUES (?, ?)");
      for (const pair of foreground.pending.values())
        if (!repair?.sessions.has(sessionKey(...pair))) queue.run(...pair);
    }
    if (repaired.length > 0) {
      const done = writer.query(
        "DELETE FROM agent_work_pending_sessions WHERE host = ? AND session_id = ?"
      );
      for (const pair of repaired) done.run(...pair);
    }
    if (foreground || stableHistoryWrite)
      writer.run(
        `INSERT INTO agent_work_repair_state VALUES (1, ?, ?)
      ON CONFLICT (singleton) DO UPDATE SET generation_id = excluded.generation_id,
        version = excluded.version`,
        [id, foreground ? 0 : (version ?? 0) + 1]
      );
    if (parts.length > 0) writeSummaryCells(writer, id, envelope, false, summaryState);
    writer.run(
      `INSERT INTO agent_work_fill_state VALUES (1, ?1, ?2, ?3, ?4, ?5, ?6, ?7)
      ON CONFLICT (singleton) DO UPDATE SET generation_id = ?1, observed_at = ?2, retention_from = ?3,
        complete_to = ?4, prepare_ms = ?5, write_ms = ?6, prepared_parts = ?7`,
      [
        id,
        closed.observedAt,
        closed.from,
        closed.to,
        prepareMs,
        Math.ceil(performance.now() - started),
        JSON.stringify(
          prepared.map(({ range, keyCount, rowCount, prepareMs }) => ({
            range,
            keyCount,
            rowCount,
            prepareMs,
          }))
        ),
      ]
    );
    return undefined;
  };
  return { write, completeFrom, stableHistoryWrite };
}

/** Closes new quarters and repairs ordinary native revisions on the foreground budget. */
export async function prepareAgentWorkFill(
  store: StoreReader,
  cut: ReadCut,
  signal: AbortSignal,
  { db, last, budgetEndsAt, inputs }: SurfaceStepContext
): Promise<WriteGeneration | PartialWrite> {
  const started = performance.now();
  if (!inputs) throw new Error("Agent work needs the candidate generation's session keys.");
  signal.throwIfAborted();
  const closed = completeCut(cut);
  const previous = savedFill(db);
  const version = previous ? pendingRepairVersion(db, previous.generation) : null;
  const prior =
    previous && previous.generation === last?.generation && previous.observedAt <= closed.observedAt
      ? previous
      : null;
  const sourceParts = prior && prior.from <= closed.from ? coveredParts(db) : [];
  const covered = new Map<number, Part>();
  for (const part of sourceParts) {
    const from = Math.max(part.from, closed.from);
    const to = Math.min(part.to, closed.to);
    if (from < to) covered.set(part.start, { start: part.start, from, to });
  }
  const sessions = indexKeys(inputs.allSessions);
  const hosts = sessionHosts(sessions.values());
  const old = prior ? savedSessions(db) : new Map<string, AgentWorkSession>();
  const added = [...sessions].flatMap(([key, pair]) => (old.has(key) ? [] : [pair]));
  const removed = [...old].flatMap(([key, pair]) => (sessions.has(key) ? [] : [pair]));
  const budget = preparationBudget(budgetEndsAt, signal, 0);
  if (!budget) throw new Error("Agent work has no time left to prepare.");
  const retained = [...covered.values()];
  const pending = prior ? pendingRepairs(db) : new Map<string, AgentWorkSession>();
  if (prior && covered.size > 0) {
    const discoveryReserve = AbortSignal.timeout(
      Math.max(0, budget.until - Date.now() - newestQuarterReadMarginMs)
    );
    const discoverySignal = AbortSignal.any([budget.readSignal, discoveryReserve]);
    discoverySignal.throwIfAborted();
    const observed = await observeRevisions(
      store,
      db,
      closed,
      prior,
      sessions,
      old,
      added,
      removed,
      sourceParts,
      covered,
      discoverySignal
    );
    discoverySignal.throwIfAborted();
    for (const [key, pair] of observed) pending.set(key, pair);
  }
  const prepared: PreparedPart[] = [];
  const edge = Math.max(closed.from, closed.to - agentWorkQuarterMs);
  const part = covered.get(floorPart(edge));
  const latest = { from: part?.to ?? edge, to: closed.to };
  if (latest.from < latest.to) {
    const rows = await prepareWithinBudget(budget, 0, () =>
      prepareAgentWorkPart(store, closed, latest, sessions, hosts, budget.readSignal)
    );
    if (rows) {
      addCoverage(covered, latest);
      prepared.push({ ...rows, range: latest });
    }
  }
  const repair = await preparePendingRepairs(
    store,
    closed,
    retained,
    pending,
    sessions,
    hosts,
    budget
  );
  signal.throwIfAborted();
  const checkpoint = last?.completeFrom;
  const { write, completeFrom } = publishPreparedParts({
    closed,
    previous,
    version,
    checkpoint,
    sourceParts,
    covered,
    prepared,
    repair,
    hosts,
    summaryState: summaryGeneration(db),
    prepareMs: Math.ceil(performance.now() - started),
    foreground: {
      replaceRoster: !prior,
      added,
      removed,
      previousCore: inputs.previousGeneration,
      attribution: indexKeys([...inputs.changedSessions, ...added]),
      pending,
    },
  });
  if (completeFrom <= closed.from) return write;
  if (last?.generation && (!prior || prior.from > closed.from)) {
    return { write, completeFrom, invalidates: true };
  }
  if (prior && checkpoint === null) return write;
  return { write, completeFrom };
}

/** Repairs queued sessions before filling gaps at the already-published observation. */
export async function prepareAgentWorkHistory(
  store: StoreReader,
  cut: ReadCut,
  signal: AbortSignal,
  { db, last, budgetEndsAt }: SurfaceStepContext
): Promise<HistoryWrite | null> {
  signal.throwIfAborted();
  const started = performance.now();
  const closed = completeCut(cut);
  const previous = savedFill(db);
  if (
    !previous ||
    !last ||
    last.generation !== previous.generation ||
    closed.observedAt !== previous.observedAt ||
    closed.from !== previous.from ||
    closed.to !== previous.to
  )
    return null;
  const version = pendingRepairVersion(db, previous.generation);
  const pending = pendingRepairs(db);
  const sourceParts = coveredParts(db);
  const gaps = uncoveredRanges(sourceParts, closed);
  if (pending.size === 0 && gaps.length === 0)
    return last.completeFrom === null ? null : () => undefined;
  const budget = preparationBudget(budgetEndsAt, signal, previous.writeMs);
  if (!budget) return null;
  const sessions = savedSessions(db);
  const hosts = sessionHosts(sessions.values());
  const covered = new Map(sourceParts.map((part) => [part.start, part]));
  const prepared: PreparedPart[] = [];
  const repair = await preparePendingRepairs(
    store,
    closed,
    sourceParts,
    pending,
    sessions,
    hosts,
    budget
  );
  if (pending.size > 0) {
    if (!repair) return null;
    const { write } = publishPreparedParts({
      closed,
      previous,
      version,
      checkpoint: last.completeFrom,
      sourceParts,
      covered,
      prepared,
      repair,
      hosts,
      summaryState: summaryGeneration(db),
      prepareMs: Math.ceil(performance.now() - started),
    });
    return { repair: write };
  }
  let expectedMs = 0;
  const hours = budget.until - Date.now() >= sixHourCaptureAllowanceMs ? 6 : 1;
  for (const range of newestRanges(gaps, hours)) {
    if (prepared.length === 6 / hours) break;
    const rows = await prepareWithinBudget(budget, expectedMs, () =>
      prepareAgentWorkPart(store, closed, range, sessions, hosts, budget.readSignal)
    );
    if (!rows) break;
    addCoverage(covered, range);
    prepared.push({ ...rows, range });
    expectedMs = Math.max(expectedMs, rows.prepareMs);
  }
  signal.throwIfAborted();
  if (prepared.length === 0) return null;
  const result = publishPreparedParts({
    closed,
    previous,
    version,
    checkpoint: last.completeFrom,
    sourceParts,
    covered,
    prepared,
    repair: null,
    hosts,
    summaryState: summaryGeneration(db),
    prepareMs: Math.ceil(performance.now() - started),
  });
  if (result.stableHistoryWrite) return { repair: result.write };
  if (result.completeFrom <= closed.from) return result.write;
  return { write: result.write, completeFrom: result.completeFrom };
}
