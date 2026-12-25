import type { Database } from "bun:sqlite";
import type { Migration, PartialWrite, SurfaceStepContext, WriteGeneration } from "../../model";
import { belongingPeriods } from "../../model/session-spans";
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
  type AgentWorkRevision,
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
type Window = { from: number; to: number };
type Part = Window & { start: number };
type PreparedPart = AgentWorkPartData & {
  range: Window;
  prepareMs: number;
  revisions?: ReadonlyMap<string, AgentWorkRevision>;
};
type ScopedPart = { range: Part; revisions: Map<string, AgentWorkRevision> };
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
    WHERE part_at % ${agentWorkPartMs} = 0 AND from_at >= part_at AND to_at <= part_at + ${agentWorkPartMs}
      AND from_at % ${agentWorkQuarterMs} = 0 AND to_at % ${agentWorkQuarterMs} = 0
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
  covered: Map<number, Part>,
  signal: AbortSignal
) {
  const revisionCut = { ...cut, previous: previous.observedAt, previousTo: cut.to };
  const changed = new Map<string, AgentWorkSession>();
  const scoped = new Map<number, ScopedPart>();
  const priorParts = new Map(covered);
  const repairs = indexKeys(added);
  const children = new Map<string, AgentWorkSession>();
  const launchParents = new Map<string, AgentWorkSession>();
  const positions = db.query<{ at: number }, [string, string]>(`SELECT bucket_at AS at
    FROM agent_work_activity WHERE host = ?1 AND session_id = ?2
    UNION SELECT bucket_at FROM agent_work_deliveries WHERE host = ?1 AND session_id = ?2
    UNION SELECT started_at FROM agent_work_launches WHERE host = ?1 AND session_id = ?2`);
  const replayPositions = db.query<{ at: number }, [string, string, number]>(`SELECT bucket_at AS at
    FROM agent_work_deliveries WHERE host = ?1 AND session_id = ?2 AND bucket_at >= ?3
    UNION SELECT bucket_at FROM agent_work_activity
      WHERE host = ?1 AND session_id = ?2 AND bucket_at >= ?3 AND kind = 'compaction'`);
  const oldLaunches = db.query<{ at: number; parent: string }, [string, string]>(
    "SELECT started_at AS at, session_id AS parent FROM agent_work_launches WHERE host = ? AND child_session = ?"
  );
  const parentLaunchHours = db.query<{ at: number }, [string, string, number, number]>(`
    SELECT min(started_at) AS at FROM agent_work_launches
    WHERE host = ?1 AND session_id = ?2 AND started_at >= ?3 AND started_at < ?4
    GROUP BY started_at / ${agentWorkPartMs}
  `);
  function revise(host: string, sessionId: string, at: number) {
    const start = floorPart(at);
    const range = priorParts.get(start);
    const key = sessionKey(host, sessionId);
    const session = sessions.get(key) ?? oldSessions.get(key);
    if (!session || !range || at >= range.to) return;
    let part = scoped.get(start);
    if (!part) {
      part = { range, revisions: new Map() };
      scoped.set(start, part);
    }
    const quarter = Math.floor(at / agentWorkQuarterMs) * agentWorkQuarterMs;
    const from = Math.max(range.from, Math.min(quarter, part.revisions.get(key)?.from ?? quarter));
    part.revisions.set(key, { session, from });
    covered.delete(start);
  }
  for (const [host, sessionId] of removed)
    for (const { at } of positions.all(host, sessionId)) revise(host, sessionId, floorPart(at));

  if (cut.from < cut.to && previous.observedAt < cut.observedAt) {
    const changesSince = createSources({}, store).changedSessions;
    if (!changesSince) throw new Error("The Agent work source has no observation reader.");
    for await (const { host, sessionId } of changesSince(revisionCut, signal)) {
      const key = sessionKey(host, sessionId);
      if (sessions.has(key) || oldSessions.has(key)) changed.set(key, [host, sessionId]);
      children.set(key, [host, sessionId]);
    }
    const hosts = new Set([...sessions.values(), ...oldSessions.values()].map(([host]) => host));
    for await (const { host, sessionId } of readAgentWorkResets(
      store,
      revisionCut,
      [...hosts],
      signal
    )) {
      const key = sessionKey(host, sessionId);
      if (sessions.has(key) || oldSessions.has(key)) repairs.set(key, [host, sessionId]);
      children.set(key, [host, sessionId]);
    }
    for await (const change of readAgentWorkChangeParts(
      store,
      revisionCut,
      [...changed.values()],
      signal
    )) {
      const {
        host,
        sessionId,
        partAt,
        earliestAt,
        wholeSession,
        launchTouched,
        replayTouched,
        launchEvidenceTouched,
      } = change;
      const key = sessionKey(host, sessionId);
      if (wholeSession) repairs.set(key, [host, sessionId]);
      if (launchTouched) children.set(key, [host, sessionId]);
      if (launchEvidenceTouched) launchParents.set(key, [host, sessionId]);
      if (partAt === null || earliestAt === null) continue;
      revise(host, sessionId, earliestAt);
      if (replayTouched)
        for (const { at } of replayPositions.all(host, sessionId, earliestAt))
          revise(host, sessionId, at);
    }
  }
  for (const [host, parent] of launchParents.values())
    for (const { at } of parentLaunchHours.all(host, parent, cut.from, cut.to))
      revise(host, parent, at);

  for (const [host, sessionId] of repairs.values())
    for (const { at } of positions.all(host, sessionId)) revise(host, sessionId, floorPart(at));
  if (cut.from < cut.to) {
    if (priorParts.size > 0) {
      for await (const { host, sessionId, partAt } of readAgentWorkNativeParts(
        store,
        revisionCut,
        [...repairs.values()].filter((pair) => sessions.has(sessionKey(...pair))),
        signal
      ))
        revise(host, sessionId, partAt);
    }
    for (const [host, child] of children.values()) {
      for (const { at, parent } of oldLaunches.all(host, child)) revise(host, parent, at);
    }
    for await (const { host, sessionId, at } of readAgentWorkChangedLaunches(
      store,
      revisionCut,
      [...children.values()],
      signal
    )) {
      if (!sessions.has(sessionKey(host, sessionId))) continue;
      revise(host, sessionId, at);
    }

    if (previous.from < cut.from && priorParts.size > 0) {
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
      for await (const { host, sessionId, earliestAt } of readAgentWorkExpiredReplays(
        store,
        revisionCut,
        [...candidates.values()],
        previous.from,
        signal
      )) {
        revise(host, sessionId, earliestAt);
        for await (const { partAt } of readAgentWorkNativeParts(
          store,
          { ...revisionCut, from: earliestAt },
          [[host, sessionId]],
          signal
        ))
          revise(host, sessionId, Math.max(earliestAt, partAt));
      }
    }
  }
  return { changed, scoped };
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
  sourceParts,
  covered,
  prepared,
  hosts,
  summaryState,
  prepareMs,
  foreground,
}: {
  closed: ReturnType<typeof completeCut>;
  previous: SavedFill | null;
  sourceParts: readonly Part[];
  covered: ReadonlyMap<number, Part>;
  prepared: readonly PreparedPart[];
  hosts: ReadonlyMap<string, string[]>;
  summaryState: string | null;
  prepareMs: number;
  foreground?: {
    replaceRoster: boolean;
    added: AgentWorkSession[];
    removed: AgentWorkSession[];
    attribution: Sessions;
    peers: ReadonlySet<string>;
    previousCore: string | null;
    previousCheckpoint: number | null | undefined;
  };
}): WriteGeneration | PartialWrite {
  const parts = [...covered.values()].sort((a, b) => a.start - b.start);
  let completeFrom = closed.to;
  for (const part of parts.toReversed()) {
    if (part.to !== completeFrom) break;
    completeFrom = part.from;
  }
  const envelope = { from: parts[0]?.from ?? closed.to, to: parts.at(-1)?.to ?? closed.to };
  const replacements = prepared.flatMap(({ range, revisions }) => (revisions ? [] : [range]));
  const newlyCovered = replacements.filter(
    ({ from, to }) => !sourceParts.some((source) => source.from <= from && source.to >= to)
  );
  const facts = prepared.flatMap(({ range, revisions }) =>
    [...(revisions?.values() ?? [])].map(
      ({ session, from }) => [...session, from, range.to] as const
    )
  );
  const launches = prepared.flatMap(({ range, revisions }) =>
    [...(revisions?.values() ?? [])].map(
      ({ session }) => [...session, range.from, range.to] as const
    )
  );
  const priorCore = foreground ? foreground.previousCore : previous?.generation;
  const reconcile = summaryState !== null && priorCore !== summaryState;
  const write: WriteGeneration = (writer, id) => {
    const started = performance.now();
    if (savedFill(writer)?.generation !== previous?.generation)
      throw new Error("The Agent work checkpoint changed during preparation.");
    if (parts.length > 0) {
      const attributed = [...(foreground?.attribution.values() ?? [])];
      const changed = reconcile
        ? indexKeys([
            ...attributed,
            ...issuePeriodChanges(writer, id).map(({ host, session }) => [host, session] as const),
          ])
        : indexKeys(attributed);
      publishAgentWorkParts(
        writer,
        id,
        {
          from: closed.from,
          replacements,
          newlyCovered,
          sessions: [...changed.values()],
          facts,
          launches,
          children: [],
          peerChanges: foreground?.peers ?? new Set<string>(),
        },
        prepared.flatMap(({ chunks }) => chunks),
        hosts
      );
    }
    writer.run("DELETE FROM agent_work_fill_parts");
    const savePart = writer.query("INSERT INTO agent_work_fill_parts VALUES (?, ?, ?)");
    for (const { start, from, to } of parts) savePart.run(start, from, to);
    if (foreground) {
      if (foreground.replaceRoster) writer.run("DELETE FROM agent_work_fill_sessions");
      const eraseSession = writer.query(
        "DELETE FROM agent_work_fill_sessions WHERE host = ? AND session_id = ?"
      );
      for (const pair of foreground.removed) eraseSession.run(...pair);
      const saveSession = writer.query("INSERT INTO agent_work_fill_sessions VALUES (?, ?)");
      for (const pair of foreground.added) saveSession.run(...pair);
    }
    writer.run("DELETE FROM agent_work_generation");
    writer.run(
      `INSERT INTO agent_work_generation (id,buckets_id,complete_from,complete_to,launch_roles_id)
      VALUES (?1,?1,?2,?3,?1)`,
      [id, completeFrom, closed.to]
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
  if (completeFrom <= closed.from) return write;
  const partial = { write, completeFrom };
  const before = foreground?.previousCheckpoint;
  if (before !== undefined && (before === null || completeFrom > before)) {
    const retraction = { ...partial, invalidates: true as const };
    return retraction;
  }
  return partial;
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
  const prepared: PreparedPart[] = [];
  const latest = { from: Math.max(closed.from, closed.to - agentWorkQuarterMs), to: closed.to };
  const latestHour = floorPart(latest.from);
  const quarterClosed = latest.from < latest.to && (!prior || prior.to < latest.to);
  const latestRead = quarterClosed
    ? await prepareWithinBudget(budget, 0, () =>
        prepareAgentWorkPart(store, closed, latest, sessions, hosts, budget.readSignal)
      )
    : null;
  if (quarterClosed && !latestRead) {
    budget.readSignal.throwIfAborted();
    throw new Error("Agent work could not prepare the newest closed quarter in time.");
  }
  let changes = {
    changed: new Map<string, AgentWorkSession>(),
    scoped: new Map<number, ScopedPart>(),
  };
  if (prior && covered.size > 0) {
    const discoveryReserve = latestRead
      ? budget.reserve
      : AbortSignal.timeout(Math.max(0, budget.until - Date.now() - newestQuarterReadMarginMs));
    const discoverySignal = AbortSignal.any([budget.readSignal, discoveryReserve]);
    discoverySignal.throwIfAborted();
    changes = await observeRevisions(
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
  }
  if (latestRead) {
    addCoverage(covered, latest);
    prepared.push({ ...latestRead, range: latest });
  }
  const knownLatest = covered.get(latestHour);
  const latestAvailable =
    !quarterClosed &&
    latest.from < latest.to &&
    (!knownLatest || knownLatest.from > latest.from || knownLatest.to < latest.to);
  let priorityRead = latestRead !== null;
  if (latestAvailable) {
    const pending = changes.scoped.get(latestHour);
    const scopedLatest =
      pending && pending.range.from <= latest.from && pending.range.to >= latest.to
        ? new Map(
            [...pending.revisions].map(([key, revision]) => [
              key,
              { ...revision, from: Math.max(latest.from, revision.from) },
            ])
          )
        : undefined;
    const rows = await prepareWithinBudget(budget, 0, () =>
      scopedLatest
        ? prepareAgentWorkRevisions(
            store,
            closed,
            latest,
            scopedLatest,
            sessions,
            hosts,
            budget.readSignal
          )
        : prepareAgentWorkPart(store, closed, latest, sessions, hosts, budget.readSignal)
    );
    if (rows) {
      addCoverage(covered, latest);
      prepared.push({ ...rows, range: latest, revisions: scopedLatest });
      priorityRead = true;
    }
  }
  let expectedMs = 0;
  const revisionsByRecency = [...changes.scoped.values()].sort(
    (a, b) => b.range.from - a.range.from
  );
  for (const plan of revisionsByRecency) {
    const range =
      priorityRead && plan.range.start === latestHour
        ? { from: plan.range.from, to: Math.min(plan.range.to, latest.from) }
        : plan.range;
    if (range.from >= range.to) continue;
    const revisions = new Map([...plan.revisions].filter(([, item]) => item.from < range.to));
    if (revisions.size === 0) {
      addCoverage(covered, range);
      continue;
    }
    const rows = await prepareWithinBudget(budget, expectedMs, () =>
      prepareAgentWorkRevisions(store, closed, range, revisions, sessions, hosts, budget.readSignal)
    );
    if (!rows) break;
    addCoverage(covered, range);
    prepared.push({ ...rows, range, revisions });
    expectedMs = Math.max(expectedMs, rows.prepareMs);
  }
  signal.throwIfAborted();
  const rosterChanges = prior ? [...added, ...removed] : [];
  return publishPreparedParts({
    closed,
    previous,
    sourceParts,
    covered,
    prepared,
    hosts,
    summaryState: summaryGeneration(db),
    prepareMs: Math.ceil(performance.now() - started),
    foreground: {
      replaceRoster: !prior,
      added,
      removed,
      previousCore: inputs.previousGeneration,
      previousCheckpoint: prior ? last?.completeFrom : undefined,
      attribution: indexKeys([
        ...inputs.changedSessions,
        ...changes.changed.values(),
        ...rosterChanges,
      ]),
      peers: new Set(rosterChanges.map(([, key]) => key)),
    },
  });
}

/** Fills earlier gaps at the already-published generation's observation. */
export async function prepareAgentWorkHistory(
  store: StoreReader,
  cut: ReadCut,
  signal: AbortSignal,
  { db, last, budgetEndsAt }: SurfaceStepContext
): Promise<WriteGeneration | PartialWrite | null> {
  signal.throwIfAborted();
  const started = performance.now();
  const closed = completeCut(cut);
  const previous = savedFill(db);
  if (
    !previous ||
    !last ||
    last.generation !== previous.generation ||
    last.completeFrom === null ||
    closed.observedAt !== previous.observedAt ||
    closed.from !== previous.from ||
    closed.to !== previous.to
  )
    return null;
  const sourceParts = coveredParts(db);
  const gaps = uncoveredRanges(sourceParts, closed);
  if (gaps.length === 0) return () => undefined;
  const budget = preparationBudget(budgetEndsAt, signal, previous.writeMs);
  if (!budget) return null;
  const sessions = savedSessions(db);
  const hosts = sessionHosts(sessions.values());
  const covered = new Map(sourceParts.map((part) => [part.start, part]));
  const prepared: PreparedPart[] = [];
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
  return publishPreparedParts({
    closed,
    previous,
    sourceParts,
    covered,
    prepared,
    hosts,
    summaryState: summaryGeneration(db),
    prepareMs: Math.ceil(performance.now() - started),
  });
}
