import type { Database } from "bun:sqlite";
import type { Migration, PartialWrite, SurfaceStepContext, WriteGeneration } from "../../model";
import { belongingPeriods } from "../../model/session-spans";
import type { HistoryWrite, SurfacePreparation } from "../../model/surface-steps";
import { createSources } from "../../sources";
import { type StoreReader, StoreResponseError, StoreUnavailableError } from "../../sources/store";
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
  trimAgentWorkPart,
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
const targetWriteMs = 3_000;
const readOverheadMs = 250;
const discoveryWindowMs = 300_000;
const foregroundDiscoveryMs = 12_000;
const repairBatchSize = 256;
const historyBatchSize = 24;
type Window = { from: number; to: number };
type Part = Window & { start: number };
type PreparedPart = AgentWorkPartData & {
  range: Window;
  prepareMs: number;
};
type PreparedRepair = AgentWorkPartData & { sessions: Sessions; ranges: readonly Window[] };
type RevisionCursor = { observedAt: number; from: number };
type BatchKind = "repair" | "history" | "discovery";
type BatchLearning = { size: number; readEach: number; writeEach: number };
type BatchSample = {
  kind: BatchKind;
  prior: BatchLearning;
  wanted: number;
  kept: number;
  readMs: number;
  rows: number;
};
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

export const agentWorkRevisionMigration: Migration = {
  id: "agent-work.014",
  sql: `CREATE TABLE agent_work_revision_state (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    observed_at INTEGER NOT NULL, retention_from INTEGER NOT NULL
  ) STRICT;
  CREATE TABLE agent_work_batch_state (
    kind TEXT PRIMARY KEY, size INTEGER NOT NULL, read_each REAL NOT NULL, write_each REAL NOT NULL
  ) WITHOUT ROWID, STRICT;`,
};

/** Reports whether discovery has searched up to the current native publication's observation. */
export function agentWorkCheckingForChangedSessions(db: Database, generation: string) {
  return (
    db
      .query(`SELECT 1 FROM agent_work_fill_state f CROSS JOIN agent_work_revision_state r
    WHERE f.generation_id = ? AND (
      r.observed_at < f.observed_at OR r.retention_from < f.retention_from
    )`)
      .get(generation) !== null
  );
}

function revisionCursor(db: Database): RevisionCursor | null {
  return db
    .query<RevisionCursor, []>(
      'SELECT observed_at AS observedAt, retention_from AS "from" FROM agent_work_revision_state'
    )
    .get();
}

const validPart = `part_at % ${agentWorkPartMs} = 0
  AND from_at >= part_at AND to_at <= part_at + ${agentWorkPartMs}
  AND from_at % ${agentWorkQuarterMs} = 0 AND to_at % ${agentWorkQuarterMs} = 0`;

/** Reports pending keys or a real gap in this published generation's retained window. */
export function hasAgentWorkRepairs(db: Database, generation: string) {
  if (agentWorkCheckingForChangedSessions(db, generation)) return true;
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

/** Reports a retained gap before the newest closed quarter. */
export function hasEarlierAgentWorkHistory(
  db: Database,
  cut: ReadCut,
  last: SurfacePreparation | null
): boolean {
  const closed = completeCut(cut);
  const to = closed.to - agentWorkQuarterMs;
  if (to <= closed.from) return false;
  const previous = savedFill(db);
  if (
    !previous ||
    previous.generation !== last?.generation ||
    previous.observedAt > closed.observedAt ||
    previous.from > closed.from
  )
    return true;
  return uncoveredRanges(coveredParts(db), { from: closed.from, to }).length > 0;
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
  if (available <= targetWriteMs) return null;
  const reserve = Math.max(targetWriteMs, Math.ceil(lastWriteMs * 1.25 + 250));
  const until = budgetEndsAt - Math.min(available - 1, reserve);
  return { until, signal };
}

type PreparationBudget = NonNullable<ReturnType<typeof preparationBudget>>;

function timedOut(error: unknown): boolean {
  const cause = error instanceof StoreUnavailableError ? error.cause : error;
  return (
    (cause instanceof DOMException && cause.name === "TimeoutError") ||
    (cause instanceof StoreResponseError &&
      (cause.clickHouseCode === 159 || cause.status === 408 || cause.status === 504))
  );
}

async function prepareWithinBudget<T>(
  budget: PreparationBudget,
  expectedMs: number,
  collect: (signal: AbortSignal) => Promise<T>,
  allowance = Infinity
) {
  const started = Date.now();
  const remaining = Math.min(budget.until - started, allowance);
  if (remaining <= expectedMs) return null;
  const reserve = AbortSignal.timeout(remaining);
  const readSignal = AbortSignal.any([budget.signal, reserve]);
  try {
    const value = await collect(readSignal);
    budget.signal.throwIfAborted();
    const elapsed = Math.max(0, Date.now() - started);
    return !reserve.aborted && elapsed < remaining ? { value, elapsed } : null;
  } catch (failure) {
    budget.signal.throwIfAborted();
    if (failure === reserve.reason || timedOut(failure)) return null;
    throw failure;
  }
}

function readLearning(db: Database, kind: BatchKind, firstRepairSize = 8): BatchLearning {
  return (
    db
      .query<BatchLearning, [string]>(`SELECT size, read_each AS readEach, write_each AS writeEach
    FROM agent_work_batch_state WHERE kind = ?`)
      .get(kind) ?? {
      size: kind === "repair" ? firstRepairSize : kind === "history" ? 4 : discoveryWindowMs,
      readEach: kind === "repair" ? 100 : kind === "history" ? 1_000 : 0.002,
      writeEach: 0.05,
    }
  );
}

function batchSize(budget: PreparationBudget, prior: BatchLearning, remaining: number) {
  const available = budget.until - Date.now() - readOverheadMs;
  return Math.max(0, Math.min(remaining, prior.size, Math.floor(available / prior.readEach)));
}

function learnBatch(db: Database, sample: BatchSample, writeMs = targetWriteMs) {
  const { kind, prior, wanted, kept, readMs, rows } = sample;
  const maximum =
    kind === "repair" ? repairBatchSize : kind === "history" ? historyBatchSize : discoveryWindowMs;
  const each = Math.max(kind === "discovery" ? 0.001 : 1, (readMs - readOverheadMs) / wanted);
  const writeEach =
    kept > 0 && kind !== "discovery"
      ? Math.max(0.001, writeMs / Math.max(rows, kept))
      : prior.writeEach;
  const basis = kept === wanted ? prior.size : wanted;
  const scaled =
    kept === 0
      ? Math.floor(wanted / 2)
      : kind === "discovery"
        ? Math.round(basis * 1.5)
        : Math.round((kept * targetWriteMs) / writeMs);
  const size = Math.max(1, Math.min(maximum, Math.round(basis * 1.5), scaled));
  const readEach =
    kept > 0 ? (prior.readEach + each) / 2 : wanted > 1 ? each : Math.min(prior.readEach, each);
  db.run(
    `INSERT INTO agent_work_batch_state VALUES (?, ?, ?, ?)
    ON CONFLICT(kind) DO UPDATE SET size = excluded.size, read_each = excluded.read_each,
      write_each = excluded.write_each`,
    [kind, size, readEach, writeEach]
  );
}

async function preparePendingRepairs(
  db: Database,
  store: StoreReader,
  cut: ReadCut,
  covered: Iterable<Part>,
  pending: Sessions,
  sessions: Sessions,
  hosts: ReadonlyMap<string, string[]>,
  budget: PreparationBudget,
  samples: BatchSample[],
  halfTurn: boolean
): Promise<PreparedRepair | null> {
  if (pending.size === 0) return null;
  const prior = readLearning(db, "repair", halfTurn ? 4 : 8);
  const size = batchSize(budget, prior, Math.min(pending.size, repairBatchSize));
  if (size === 0) return null;
  const entries = [...pending].slice(0, size);
  const batch = new Map(entries);
  const ranges: Window[] = [];
  for (const part of [...covered].sort((a, b) => a.start - b.start)) {
    const tail = ranges.at(-1);
    if (tail && tail.to === part.from) tail.to = part.to;
    else ranges.push({ from: part.from, to: part.to });
  }
  const started = Date.now();
  const read = await prepareWithinBudget(budget, readOverheadMs + prior.readEach * size, (signal) =>
    prepareAgentWorkRevisions(store, cut, ranges, batch, sessions, hosts, signal)
  );
  if (!read) {
    samples.push({
      kind: "repair",
      prior,
      wanted: size,
      kept: 0,
      readMs: Date.now() - started,
      rows: 0,
    });
    return null;
  }
  const { data, kept } = trimAgentWorkPart(
    read.value,
    entries.map(([key]) => key),
    targetWriteMs / prior.writeEach,
    "session"
  );
  samples.push({
    kind: "repair",
    prior,
    wanted: size,
    kept,
    readMs: read.elapsed,
    rows: data.rowCount,
  });
  return { ...data, sessions: new Map(entries.slice(0, kept)), ranges };
}

function publishedRoster(db: Database): Sessions {
  return indexKeys(
    db
      .query<{ host: string; id: string }, []>(`
    SELECT host, session_id AS id FROM memberships
    UNION SELECT host, session_id AS id FROM experiment_memberships
  `)
      .all()
      .map(({ host, id }) => [host, id])
  );
}

async function prepareEarlierPart(
  db: Database,
  store: StoreReader,
  closed: ReadCut,
  gap: Window,
  sessions: Sessions,
  hosts: ReadonlyMap<string, string[]>,
  budget: PreparationBudget,
  samples: BatchSample[]
): Promise<PreparedPart | null> {
  const prior = readLearning(db, "history");
  const count = (gap.to - gap.from) / agentWorkQuarterMs;
  const size = batchSize(budget, prior, Math.min(count, historyBatchSize));
  if (size === 0) return null;
  const range = { from: gap.to - size * agentWorkQuarterMs, to: gap.to };
  const started = Date.now();
  const read = await prepareWithinBudget(budget, readOverheadMs + prior.readEach * size, (signal) =>
    prepareAgentWorkPart(store, closed, range, sessions, hosts, signal)
  );
  if (!read) {
    samples.push({
      kind: "history",
      prior,
      wanted: size,
      kept: 0,
      readMs: Date.now() - started,
      rows: 0,
    });
    return null;
  }
  const quarters = Array.from({ length: size }, (_, i) => range.to - (i + 1) * agentWorkQuarterMs);
  const { data, kept } = trimAgentWorkPart(
    read.value,
    quarters,
    targetWriteMs / prior.writeEach,
    "quarter"
  );
  samples.push({
    kind: "history",
    prior,
    wanted: size,
    kept,
    readMs: read.elapsed,
    rows: data.rowCount,
  });
  return {
    ...data,
    range: { from: range.to - kept * agentWorkQuarterMs, to: range.to },
    prepareMs: read.elapsed,
  };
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
  history,
  learningOnly,
  adopting,
  cursor,
  oldCursor,
  queued,
  samples,
  sourceParts,
  covered,
  prepared,
  repair,
  hosts,
  summaryState,
  prepareMs,
  roster,
}: {
  closed: ReturnType<typeof completeCut>;
  previous: SavedFill | null;
  version: number | null;
  checkpoint: number | null | undefined;
  history: boolean;
  learningOnly: boolean;
  adopting: boolean;
  cursor: RevisionCursor;
  oldCursor: RevisionCursor | null;
  queued: Sessions;
  samples: readonly BatchSample[];
  sourceParts: readonly Part[];
  covered: ReadonlyMap<number, Part>;
  prepared: readonly PreparedPart[];
  repair: PreparedRepair | null;
  hosts: ReadonlyMap<string, string[]>;
  summaryState: string | null;
  prepareMs: number;
  roster?: {
    save: boolean;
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
  const extendsCoverage = prepared.length > 0 && checkpoint != null && completeFrom < checkpoint;
  const stableHistoryWrite =
    history &&
    !extendsCoverage &&
    previous !== null &&
    checkpoint !== undefined &&
    (adopting ||
      repair !== null ||
      checkpoint === null ||
      (completeFrom > closed.from && completeFrom >= checkpoint));
  const priorCore = roster ? roster.previousCore : previous?.generation;
  const reconcile = summaryState !== null && priorCore !== summaryState;
  const write: WriteGeneration = (writer, id) => {
    const started = performance.now();
    const current = savedFill(writer);
    const currentVersion = current ? pendingRepairVersion(writer, current.generation) : null;
    const searched = revisionCursor(writer);
    if (
      current?.generation !== previous?.generation ||
      currentVersion !== version ||
      searched?.observedAt !== oldCursor?.observedAt ||
      searched?.from !== oldCursor?.from
    )
      throw new Error("The Agent work checkpoint changed during preparation.");
    if (learningOnly) {
      for (const sample of samples) learnBatch(writer, sample);
      return undefined;
    }
    const refreshCells =
      parts.length > 0 &&
      (adopting ||
        prepared.length > 0 ||
        repaired.length > 0 ||
        (roster?.attribution.size ?? 0) > 0 ||
        (roster?.added.length ?? 0) > 0 ||
        (roster?.removed.length ?? 0) > 0);
    if (refreshCells) {
      const changed = indexKeys([...(roster?.attribution.values() ?? []), ...repaired]);
      for (const [key] of roster?.pending ?? [])
        if (!repair?.sessions.has(key)) changed.delete(key);
      if (reconcile)
        for (const { host, session } of issuePeriodChanges(writer, id))
          changed.set(sessionKey(host, session), [host, session]);
      const peerChanges = new Set(repaired.map(([, session]) => session));
      for (const pair of roster?.added ?? [])
        if (!roster?.pending.has(sessionKey(...pair))) peerChanges.add(pair[1]);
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
    if (adopting || prepared.length > 0) {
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
    if (roster?.save) {
      const eraseSession = writer.query(
        "DELETE FROM agent_work_fill_sessions WHERE host = ? AND session_id = ?"
      );
      for (const pair of roster.removed) eraseSession.run(...pair);
      const saveSession = writer.query(
        "INSERT OR IGNORE INTO agent_work_fill_sessions VALUES (?, ?)"
      );
      for (const pair of roster.added) saveSession.run(...pair);
    }
    if (adopting && previous === null) writer.run("DELETE FROM agent_work_pending_sessions");
    const queue = writer.query("INSERT OR IGNORE INTO agent_work_pending_sessions VALUES (?, ?)");
    for (const pair of queued.values())
      if (!repair?.sessions.has(sessionKey(...pair))) queue.run(...pair);
    if (repaired.length > 0) {
      const done = writer.query(
        "DELETE FROM agent_work_pending_sessions WHERE host = ? AND session_id = ?"
      );
      for (const pair of repaired) done.run(...pair);
    }
    if (adopting || (stableHistoryWrite && refreshCells))
      writer.run(
        `INSERT INTO agent_work_repair_state VALUES (1, ?, ?)
      ON CONFLICT (singleton) DO UPDATE SET generation_id = excluded.generation_id,
        version = excluded.version`,
        [id, adopting ? 0 : (version ?? 0) + 1]
      );
    if (refreshCells) writeSummaryCells(writer, id, envelope, false, summaryState);
    writer.run(
      `INSERT INTO agent_work_revision_state VALUES (1, ?, ?)
      ON CONFLICT (singleton) DO UPDATE SET observed_at = excluded.observed_at,
        retention_from = excluded.retention_from`,
      [cursor.observedAt, cursor.from]
    );
    const writeMs = Math.max(performance.now() - started, 1);
    for (const sample of samples) learnBatch(writer, sample, writeMs);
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
        Math.ceil(writeMs),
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

async function preparePublication(
  store: StoreReader,
  cut: ReadCut,
  signal: AbortSignal,
  { db, last, budgetEndsAt, inputs, historyGeneration, historyPhase }: SurfaceStepContext,
  history: boolean
) {
  const started = performance.now();
  const earlierOnly = historyPhase === "earlier";
  signal.throwIfAborted();
  const closed = completeCut(cut);
  const previous = savedFill(db);
  const version = previous ? pendingRepairVersion(db, previous.generation) : null;
  const prior =
    previous && previous.generation === last?.generation && previous.observedAt <= closed.observedAt
      ? previous
      : null;
  const adopting = !history || previous?.generation !== (historyGeneration ?? last?.generation);
  const sourceParts = prior && prior.from <= closed.from ? coveredParts(db) : [];
  const covered = new Map<number, Part>();
  for (const part of sourceParts) {
    const from = Math.max(part.from, closed.from);
    const to = Math.min(part.to, closed.to);
    if (from < to) covered.set(part.start, { start: part.start, from, to });
  }
  const retain = [...covered.values()];
  const sessions = inputs ? indexKeys(inputs.allSessions) : publishedRoster(db);
  const hosts = sessionHosts(sessions.values());
  const old = savedSessions(db);
  const added = [...sessions].flatMap(([key, pair]) => (old.has(key) ? [] : [pair]));
  const removed = [...old].flatMap(([key, pair]) => (sessions.has(key) ? [] : [pair]));
  const budget = preparationBudget(budgetEndsAt, signal, prior?.writeMs ?? 0);
  if (!budget) return null;
  const samples: BatchSample[] = [];
  const prepared: PreparedPart[] = [];
  const edge = Math.max(closed.from, closed.to - agentWorkQuarterMs);
  if (adopting && !earlierOnly) {
    const latest = { from: covered.get(floorPart(edge))?.to ?? edge, to: closed.to };
    if (latest.from < latest.to) {
      const read = await prepareWithinBudget(budget, 0, (readSignal) =>
        prepareAgentWorkPart(store, closed, latest, sessions, hosts, readSignal)
      );
      if (read) {
        addCoverage(covered, latest);
        prepared.push({ ...read.value, range: latest, prepareMs: read.elapsed });
      }
    }
  }

  const oldCursor = revisionCursor(db);
  const desired = { observedAt: closed.observedAt, from: closed.from };
  let cursor = prior ? (oldCursor ?? { observedAt: prior.observedAt, from: prior.from }) : desired;
  const queued = prior ? indexKeys(removed) : new Map<string, AgentWorkSession>();
  let scannedRoster = !prior || retain.length === 0;
  let discoveryTimedOut = false;
  if (scannedRoster) cursor = desired;
  if (
    !earlierOnly &&
    prior &&
    !scannedRoster &&
    (cursor.observedAt < desired.observedAt || cursor.from < desired.from || added.length > 0)
  ) {
    const learning = readLearning(db, "discovery");
    const delta = Math.max(1, desired.observedAt - cursor.observedAt);
    const size = batchSize(budget, learning, delta);
    if (size > 0) {
      const to = Math.min(desired.observedAt, cursor.observedAt + size);
      const began = Date.now();
      const read = await prepareWithinBudget(
        budget,
        readOverheadMs + learning.readEach * size,
        (readSignal) =>
          observeRevisions(
            store,
            db,
            { ...closed, observedAt: to },
            { ...prior, ...cursor },
            sessions,
            old,
            added,
            removed,
            sourceParts,
            new Map(retain.map((part) => [part.start, part])),
            readSignal
          ),
        history ? Infinity : foregroundDiscoveryMs
      );
      samples.push({
        kind: "discovery",
        prior: learning,
        wanted: size,
        kept: read ? size : 0,
        readMs: Date.now() - began,
        rows: 0,
      });
      discoveryTimedOut = read === null;
      if (read) {
        cursor = { observedAt: to, from: desired.from };
        scannedRoster = true;
        for (const [key, pair] of read.value) queued.set(key, pair);
      }
    }
  }

  const pending = prior ? pendingRepairs(db) : new Map<string, AgentWorkSession>();
  let addedToQueue = false;
  for (const [key, pair] of queued) {
    if (!pending.has(key)) addedToQueue = true;
    pending.set(key, pair);
  }
  const repair =
    earlierOnly || (!history && discoveryTimedOut)
      ? null
      : await preparePendingRepairs(
          db,
          store,
          closed,
          retain,
          pending,
          sessions,
          hosts,
          budget,
          samples,
          historyPhase === "repairs"
        );
  const discoveryFinished =
    cursor.observedAt === desired.observedAt && cursor.from === desired.from;
  const gaps = uncoveredRanges(
    [...covered.values()].sort((a, b) => a.start - b.start),
    closed
  );
  if (
    earlierOnly ||
    (history && historyPhase !== "repairs" && !adopting && pending.size === 0 && discoveryFinished)
  ) {
    const gap = earlierOnly ? gaps.findLast(({ from }) => from < edge) : gaps.at(-1);
    if (gap) {
      const earlier = await prepareEarlierPart(
        db,
        store,
        closed,
        earlierOnly ? { from: gap.from, to: Math.min(gap.to, edge) } : gap,
        sessions,
        hosts,
        budget,
        samples
      );
      if (earlier) {
        addCoverage(covered, earlier.range);
        prepared.push(earlier);
      }
    }
  }
  signal.throwIfAborted();

  const checkpoint = last?.generation ? last.completeFrom : undefined;
  const advancedObservation =
    oldCursor?.observedAt !== cursor.observedAt || oldCursor?.from !== cursor.from;
  const completesCoverage = checkpoint != null && gaps.length === 0;
  const reconcilesRoster = scannedRoster && (added.length > 0 || removed.length > 0);
  const learningOnly =
    history &&
    !adopting &&
    prepared.length === 0 &&
    !repair &&
    !addedToQueue &&
    !advancedObservation &&
    !completesCoverage &&
    !reconcilesRoster;
  const committedSamples = learningOnly ? samples.filter(({ kept }) => kept === 0) : samples;
  if (
    (history && adopting && !prior && covered.size === 0) ||
    (learningOnly && committedSamples.length === 0)
  )
    return null;
  const publish = publishPreparedParts({
    closed,
    previous,
    version,
    checkpoint,
    history,
    learningOnly,
    adopting,
    cursor,
    oldCursor,
    queued,
    samples: committedSamples,
    sourceParts,
    covered,
    prepared,
    repair,
    hosts,
    summaryState: summaryGeneration(db),
    prepareMs: Math.ceil(performance.now() - started),
    roster:
      adopting || added.length > 0 || removed.length > 0
        ? {
            save: scannedRoster,
            added,
            removed,
            previousCore: inputs
              ? inputs.previousGeneration
              : adopting
                ? null
                : (previous?.generation ?? null),
            attribution: indexKeys([...(inputs?.changedSessions ?? []), ...added]),
            pending,
          }
        : undefined,
  });
  return {
    ...publish,
    learningOnly,
    from: closed.from,
    preserving: prior !== null && prior.from <= closed.from,
  };
}

/** Closes the newest quarter before spending the remaining foreground budget on revisions. */
export async function prepareAgentWorkFill(
  store: StoreReader,
  cut: ReadCut,
  signal: AbortSignal,
  context: SurfaceStepContext
): Promise<WriteGeneration | PartialWrite> {
  if (!context.inputs) throw new Error("Agent work needs the candidate generation's session keys.");
  const result = await preparePublication(store, cut, signal, context, false);
  if (!result) throw new Error("Agent work has no time left to prepare.");
  const { write, completeFrom, from, preserving } = result;
  if (completeFrom <= from || (preserving && context.last?.completeFrom === null)) return write;
  if (context.last?.generation && !preserving) return { write, completeFrom, invalidates: true };
  return { write, completeFrom };
}

/** Recovers the published core generation and repairs changed sessions before older gaps. */
export async function prepareAgentWorkHistory(
  store: StoreReader,
  cut: ReadCut,
  signal: AbortSignal,
  context: SurfaceStepContext
): Promise<HistoryWrite | null> {
  const result = await preparePublication(store, cut, signal, context, true);
  if (!result) return null;
  const { write, completeFrom, stableHistoryWrite, learningOnly, from } = result;
  if (learningOnly) return { repair: write, progressed: false };
  if (stableHistoryWrite) return { repair: write };
  if (completeFrom <= from && context.last?.generation) return write;
  return { write, completeFrom };
}
