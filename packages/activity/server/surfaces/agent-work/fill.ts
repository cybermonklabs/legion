import type { Database } from "bun:sqlite";
import type { Migration, PartialWrite, SurfaceStepContext, WriteGeneration } from "../../model";
import { belongingPeriods } from "../../model/session-spans";
import { createSources } from "../../sources";
import type { StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import {
  type AgentWorkSession,
  agentWorkQuarterMs,
  readAgentWorkQuarterKeys,
  sessionKey,
} from "./source";
import {
  type AgentWorkPartData,
  completeCut,
  indexKeys,
  prepareAgentWorkPart,
  publishAgentWorkParts,
  sessionHosts,
} from "./storage";
import { writeSummaryCells } from "./summary-cells";
import {
  agentWorkPartMs,
  readAgentWorkChangedLaunches,
  readAgentWorkChangeParts,
  readAgentWorkExpiredReplays,
  readAgentWorkNativeParts,
  readAgentWorkResets,
} from "./warm-source";

export const agentWorkSurface = "agent-work";
const minimumWriteMs = 8_000;
type Window = { from: number; to: number };
type Part = Window & { start: number };
type PreparedPart = AgentWorkPartData & { range: Window; prepareMs: number };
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

function issuePeriodChanges(db: Database) {
  const fresh = belongingPeriods(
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
  const repairs = indexKeys(added);
  const children = new Map<string, AgentWorkSession>();
  const positions = db.query<{ at: number }, [string, string]>(`SELECT bucket_at AS at
    FROM agent_work_activity WHERE host = ?1 AND session_id = ?2
    UNION SELECT bucket_at FROM agent_work_deliveries WHERE host = ?1 AND session_id = ?2
    UNION SELECT started_at FROM agent_work_launches WHERE host = ?1 AND session_id = ?2`);
  const replayPositions = db.query<{ at: number }, [string, string, number]>(`SELECT bucket_at AS at
    FROM agent_work_deliveries WHERE host = ?1 AND session_id = ?2 AND bucket_at >= ?3
    UNION SELECT bucket_at FROM agent_work_activity
      WHERE host = ?1 AND session_id = ?2 AND bucket_at >= ?3 AND kind = 'compaction'`);
  const oldLaunches = db.query<{ at: number }, [string, string]>(
    "SELECT started_at AS at FROM agent_work_launches WHERE host = ? AND child_session = ?"
  );
  const hide = (at: number) => {
    covered.delete(floorPart(at));
  };
  for (const pair of removed) for (const { at } of positions.all(...pair)) hide(at);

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
      const { host, sessionId, partAt, earliestAt, wholeSession, launchTouched, replayTouched } =
        change;
      const key = sessionKey(host, sessionId);
      if (wholeSession) repairs.set(key, [host, sessionId]);
      if (launchTouched) children.set(key, [host, sessionId]);
      if (partAt === null || earliestAt === null) continue;
      const priorPart = covered.get(partAt);
      if (priorPart && earliestAt < priorPart.to) covered.delete(partAt);
      if (replayTouched)
        for (const { at } of replayPositions.all(host, sessionId, earliestAt)) hide(at);
    }
  }

  for (const pair of repairs.values()) for (const { at } of positions.all(...pair)) hide(at);
  if (cut.from < cut.to) {
    if (covered.size > 0) {
      for await (const { partAt } of readAgentWorkNativeParts(
        store,
        revisionCut,
        [...repairs.values()].filter((pair) => sessions.has(sessionKey(...pair))),
        signal
      ))
        covered.delete(partAt);
    }
    for (const pair of children.values()) for (const { at } of oldLaunches.all(...pair)) hide(at);
    for await (const { host, sessionId, at } of readAgentWorkChangedLaunches(
      store,
      revisionCut,
      [...children.values()],
      signal
    ))
      if (sessions.has(sessionKey(host, sessionId))) hide(at);

    if (previous.from < cut.from && covered.size > 0) {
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
        hide(earliestAt);
        for await (const { partAt } of readAgentWorkNativeParts(
          store,
          { ...revisionCut, from: earliestAt },
          [[host, sessionId]],
          signal
        ))
          covered.delete(partAt);
      }
    }
  }
  return changed;
}

/** Prepares newest complete parts, with an independent deadline that leaves time for publication. */
export async function prepareAgentWorkFill(
  store: StoreReader,
  cut: ReadCut,
  signal: AbortSignal,
  { db, last, budgetEndsAt, inputs }: SurfaceStepContext
): Promise<WriteGeneration | PartialWrite> {
  const prepareStarted = performance.now();
  if (!inputs) throw new Error("Agent work needs the candidate generation's session keys.");
  signal.throwIfAborted();
  const closed = completeCut(cut);
  const previous = savedFill(db);
  const sameCheckpoint = previous?.generation === last?.generation;
  const resumable = previous && sameCheckpoint && previous.observedAt <= closed.observedAt;
  const prior = resumable ? previous : null;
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
  const summaryState =
    db
      .query<{ generation: string }, []>(
        "SELECT generation_id AS generation FROM agent_work_summary_cell_state"
      )
      .get()?.generation ?? null;
  const available = budgetEndsAt - Date.now();
  if (available <= 1) throw new Error("Agent work has no time left to prepare a part.");
  const writeReserve = Math.min(
    available - 1,
    Math.max(minimumWriteMs, Math.ceil((prior?.writeMs ?? 0) * 1.25 + 500))
  );
  const prepareUntil = budgetEndsAt - writeReserve;
  const remaining = prepareUntil - Date.now();
  if (remaining <= 0) throw new Error("Agent work has no time left to prepare a part.");
  const reserve = AbortSignal.timeout(remaining);
  const prepareSignal = AbortSignal.any([signal, reserve]);
  const nativeChanges = prior
    ? await observeRevisions(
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
        prepareSignal
      )
    : new Map<string, AgentWorkSession>();
  const rosterChanges = prior ? [...added, ...removed] : [];
  const attribution = indexKeys([
    ...inputs.changedSessions,
    ...nativeChanges.values(),
    ...rosterChanges,
  ]);
  const peers = new Set(rosterChanges.map(([, key]) => key));

  const prepared: PreparedPart[] = [];
  let expectedMs = 0;
  for (
    let start = floorPart(closed.to - 1);
    start + agentWorkPartMs > closed.from;
    start -= agentWorkPartMs
  ) {
    const from = Math.max(start, closed.from);
    const to = Math.min(start + agentWorkPartMs, closed.to);
    if (from >= to) break;
    const current = covered.get(start);
    if (current && current.from <= from && current.to >= to) continue;
    const availableMs = prepareUntil - Date.now();
    if (availableMs <= expectedMs || reserve.aborted) break;
    const range = { from: current?.from === from ? current.to : from, to };
    const started = Date.now();
    try {
      const rows = await prepareAgentWorkPart(store, closed, range, sessions, hosts, prepareSignal);
      const prepareMs = Math.max(0, Date.now() - started);
      if (Date.now() >= prepareUntil) break;
      covered.set(start, { start, from, to });
      prepared.push({ ...rows, range, prepareMs });
      expectedMs = Math.max(expectedMs, prepareMs);
    } catch (failure) {
      signal.throwIfAborted();
      if (!reserve.aborted) throw failure;
      break;
    }
  }
  signal.throwIfAborted();
  if (!prior && prepared.length === 0 && closed.from < closed.to)
    throw new Error("Agent work could not prepare its first part in time.");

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
  const dirtyMemberships = summaryState !== null && inputs.previousGeneration !== summaryState;
  const prepareMs = Math.ceil(performance.now() - prepareStarted);
  const write: WriteGeneration = (writer, id) => {
    const started = performance.now();
    if (savedFill(writer)?.generation !== previous?.generation)
      throw new Error("The Agent work checkpoint changed during preparation.");
    const changed = dirtyMemberships
      ? indexKeys([
          ...attribution.values(),
          ...issuePeriodChanges(writer).map(({ host, session }) => [host, session] as const),
        ])
      : attribution;
    publishAgentWorkParts(
      writer,
      {
        from: closed.from,
        replacements,
        newlyCovered,
        sessions: [...changed.values()],
        facts: [],
        launches: [],
        children: [],
        peerChanges: peers,
      },
      prepared.flatMap(({ chunks }) => chunks),
      hosts
    );
    writer.run("DELETE FROM agent_work_fill_parts");
    const savePart = writer.query("INSERT INTO agent_work_fill_parts VALUES (?, ?, ?)");
    for (const { start, from, to } of parts) savePart.run(start, from, to);
    if (!prior) writer.run("DELETE FROM agent_work_fill_sessions");
    const eraseSession = writer.query(
      "DELETE FROM agent_work_fill_sessions WHERE host = ? AND session_id = ?"
    );
    for (const pair of removed) eraseSession.run(...pair);
    const saveSession = writer.query("INSERT INTO agent_work_fill_sessions VALUES (?, ?)");
    for (const pair of added) saveSession.run(...pair);
    writer.run("DELETE FROM agent_work_generation");
    writer.run(
      `INSERT INTO agent_work_generation (id,buckets_id,complete_from,complete_to,launch_roles_id)
      VALUES (?1,?1,?2,?3,?1)`,
      [id, completeFrom, closed.to]
    );
    writeSummaryCells(writer, id, envelope, false, summaryState);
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
          prepared.map((part) => ({
            range: part.range,
            keyCount: part.keyCount,
            rowCount: part.rowCount,
            prepareMs: part.prepareMs,
          }))
        ),
      ]
    );
    return undefined;
  };
  return completeFrom > closed.from ? { write, completeFrom } : write;
}
