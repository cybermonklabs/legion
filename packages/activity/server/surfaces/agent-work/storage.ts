import { Database, type SQLQueryBindings, type Statement } from "bun:sqlite";
import type { Migration, SurfaceStepContext, WriteGeneration } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import { attributeDeliveries } from "./attribution";
import { hasLaunchKinds, launchKindInsert } from "./launch-kinds";
import {
  type AgentWorkAggregate,
  type AgentWorkKeys,
  type AgentWorkLaunch,
  type AgentWorkSession,
  agentWorkQuarterMs,
  readAgentWork,
  readAgentWorkQuarterKeys,
  readSubagentWork,
  sessionKey,
} from "./source";
import {
  readAgentWorkChangedLaunches,
  readAgentWorkChanges,
  readAgentWorkExpiredReplays,
  readAgentWorkResets,
} from "./warm-source";
import {
  clearWarmScope,
  publishWarmScope,
  stageWarmScope,
  type WarmScope,
  warmInsert,
} from "./warm-storage";

const indexes = [
  "agent_work_activity_order ON agent_work_activity (kind,bucket_at DESC,host DESC,session_id DESC,name DESC)",
  "agent_work_activity_at ON agent_work_activity (bucket_at)",
  "agent_work_deliveries_order ON agent_work_deliveries (bucket_at DESC,host DESC,session_id DESC,name DESC,channel DESC)",
  "agent_work_deliveries_peer ON agent_work_deliveries (peer_host,peer_session,bucket_at) WHERE peer_host IS NOT NULL AND peer_session IS NOT NULL",
  "agent_work_deliveries_peer_session ON agent_work_deliveries (peer_session) WHERE peer_session IS NOT NULL",
  "agent_work_launches_order ON agent_work_launches (started_at DESC,host DESC,session_id DESC,child_session DESC)",
  "agent_work_launches_child ON agent_work_launches (host,child_session)",
];
const createIndexes = indexes.map((index) => `CREATE INDEX ${index};`).join("\n");

export const migrations: readonly Migration[] = [
  {
    id: "agent-work.001",
    sql: `
      CREATE TABLE agent_work_events (
        host TEXT NOT NULL, session_id TEXT NOT NULL, at INTEGER NOT NULL, id TEXT NOT NULL,
        kind TEXT NOT NULL CHECK (kind IN ('command', 'model', 'subagent', 'message', 'compaction')),
        name TEXT NOT NULL, detail TEXT, duration_ms INTEGER, output_tokens INTEGER,
        peer_session TEXT, peer_host TEXT, channel TEXT, result TEXT,
        before_at INTEGER, before_text TEXT, after_at INTEGER, after_text TEXT,
        PRIMARY KEY (host, session_id, at, id)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX agent_work_events_at ON agent_work_events (at);
      CREATE INDEX agent_work_events_kind_at ON agent_work_events
        (kind, at DESC, host DESC, session_id DESC, id DESC);
      CREATE INDEX agent_work_messages_peer ON agent_work_events (peer_host, peer_session, at)
        WHERE kind = 'message' AND peer_host IS NOT NULL AND peer_session IS NOT NULL;
      CREATE INDEX agent_work_message_session ON agent_work_events (peer_session)
        WHERE kind = 'message' AND peer_session IS NOT NULL;
      CREATE INDEX agent_work_subagent_child ON agent_work_events (peer_host, peer_session)
        WHERE kind = 'subagent';
      CREATE TABLE agent_work_generation (id TEXT PRIMARY KEY NOT NULL) WITHOUT ROWID, STRICT;
    `,
  },
  {
    id: "agent-work.003",
    sql: `
      ALTER TABLE agent_work_generation ADD COLUMN buckets_id TEXT;
      DELETE FROM agent_work_events;
      DELETE FROM agent_work_generation;
      CREATE INDEX agent_work_messages_session_at ON agent_work_events (host, session_id, at)
        WHERE kind = 'message';
      CREATE TABLE agent_work_buckets (
        host TEXT NOT NULL, session_id TEXT NOT NULL, bucket_at INTEGER NOT NULL,
        kind TEXT NOT NULL, name TEXT NOT NULL, count INTEGER NOT NULL, timed INTEGER NOT NULL,
        duration_ms INTEGER, output_tokens INTEGER,
        PRIMARY KEY (host, session_id, bucket_at, kind, name)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX agent_work_buckets_at ON agent_work_buckets (bucket_at);
      CREATE INDEX agent_work_buckets_messages_session_at ON agent_work_buckets (host, session_id, bucket_at)
        WHERE kind = 'message';
    `,
  },
  {
    id: "agent-work.004",
    sql: `
      DROP TABLE agent_work_events;
      DROP TABLE agent_work_buckets;
      DELETE FROM agent_work_generation;
      ALTER TABLE agent_work_generation ADD COLUMN complete_from INTEGER;
      ALTER TABLE agent_work_generation ADD COLUMN complete_to INTEGER;
      CREATE TABLE agent_work_activity (
        host TEXT NOT NULL, session_id TEXT NOT NULL, bucket_at INTEGER NOT NULL,
        kind TEXT NOT NULL CHECK (kind IN ('command','model','compaction')), name TEXT NOT NULL,
        count INTEGER NOT NULL CHECK (count > 0), timed INTEGER NOT NULL CHECK (timed BETWEEN 0 AND count),
        duration_ms INTEGER, output_tokens INTEGER, first_at INTEGER NOT NULL, last_at INTEGER NOT NULL,
        PRIMARY KEY (host,session_id,bucket_at,kind,name)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE agent_work_deliveries (
        host TEXT NOT NULL, session_id TEXT NOT NULL, bucket_at INTEGER NOT NULL,
        name TEXT NOT NULL, channel TEXT NOT NULL, count INTEGER NOT NULL CHECK (count > 0),
        peer_session TEXT, peer_host TEXT, source_issue TEXT, target_issue TEXT,
        first_at INTEGER NOT NULL, last_at INTEGER NOT NULL,
        PRIMARY KEY (host,session_id,bucket_at,name,channel)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE agent_work_launches (
        host TEXT NOT NULL, session_id TEXT NOT NULL, child_session TEXT NOT NULL,
        started_at INTEGER NOT NULL, ended_at INTEGER, name TEXT NOT NULL,
        PRIMARY KEY (host,session_id,child_session)
      ) WITHOUT ROWID, STRICT;
      ${createIndexes}
    `,
  },
  {
    id: "agent-work.007",
    sql: "DELETE FROM agent_work_generation;",
  },
  {
    id: "agent-work.008",
    sql: `
      CREATE TABLE agent_work_launch_roles (
        host TEXT NOT NULL, session_id TEXT NOT NULL, child_session TEXT NOT NULL, role TEXT NOT NULL,
        PRIMARY KEY (host,session_id,child_session)
      ) WITHOUT ROWID, STRICT;
      ALTER TABLE agent_work_generation ADD COLUMN launch_roles_id TEXT;
      DELETE FROM agent_work_generation;
    `,
  },
];

type QuarterRow = AgentWorkAggregate | AgentWorkLaunch;
type AgentWorkStep = {
  surface: string;
  prepare(
    cut: ReadCut,
    signal: AbortSignal,
    inputs?: AgentWorkKeys | SurfaceStepContext,
    readDb?: Database
  ): Promise<WriteGeneration>;
};
type Published = {
  id: string;
  from: number;
  to: number;
  observedAt: number;
  completeFrom: number;
  completeTo: number;
  sessions: Map<string, AgentWorkSession>;
};

export function indexKeys(keys: Iterable<AgentWorkSession>) {
  const sessions = new Map<string, AgentWorkSession>();
  for (const [host, id] of keys) {
    if (!host || !id) throw new Error("Agent work requires nonempty host and session keys.");
    sessions.set(sessionKey(host, id), [host, id]);
  }
  return sessions;
}

export function sessionHosts(sessions: Iterable<AgentWorkSession>) {
  const hosts = new Map<string, string[]>();
  for (const [host, id] of sessions) {
    const existing = hosts.get(id);
    if (existing) existing.push(host);
    else hosts.set(id, [host]);
  }
  return hosts;
}

function savedPublication(db: Database, id: string): Published | null {
  return db.transaction(() => {
    const saved = db
      .query<
        Omit<Published, "sessions">,
        [string]
      >(`SELECT g.id, g.start_at AS "from", g.end_at AS "to",
      g.observed_at AS observedAt, a.complete_from AS completeFrom, a.complete_to AS completeTo
      FROM generation g JOIN agent_work_generation a ON a.id = g.id AND a.buckets_id = g.id
      WHERE g.id = ? AND a.complete_from IS NOT NULL AND a.complete_to IS NOT NULL
        AND a.launch_roles_id = g.id`)
      .get(id);
    if (!saved) return null;
    const sessions = db
      .query<{ host: string; session_id: string }, []>(`SELECT host,session_id FROM memberships
      UNION SELECT host,session_id FROM experiment_memberships`)
      .all();
    return {
      ...saved,
      sessions: indexKeys(sessions.map(({ host, session_id }) => [host, session_id])),
    };
  })();
}

function retiredDeliveryKeys(db: Database, from: number): AgentWorkSession[] {
  return db
    .query<
      { host: string; session_id: string },
      [number]
    >(`SELECT host,session_id FROM agent_work_deliveries
    WHERE bucket_at < ?1 UNION SELECT host,session_id FROM agent_work_activity
    WHERE bucket_at < ?1 AND kind = 'compaction'`)
    .all(from)
    .map(({ host, session_id }) => [host, session_id]);
}

export function completeCut(cut: ReadCut) {
  const observedAt = cut.observedAt ?? cut.to;
  const to = Math.floor(Math.min(cut.to, observedAt) / agentWorkQuarterMs) * agentWorkQuarterMs;
  const from = Math.min(to, Math.ceil(cut.from / agentWorkQuarterMs) * agentWorkQuarterMs);
  return { ...cut, from, to, observedAt };
}

const activityInsert = `INSERT INTO agent_work_activity
  (host,session_id,bucket_at,kind,name,count,timed,duration_ms,output_tokens,first_at,last_at)
  VALUES (?,?,?,?,?,?,?,?,?,?,?)`;
const deliveryInsert = `INSERT INTO agent_work_deliveries
  (host,session_id,bucket_at,name,channel,count,peer_session,peer_host,first_at,last_at)
  VALUES (?,?,?,?,?,?,?,?,?,?)`;
const launchInsert = `INSERT INTO agent_work_launches
  (host,session_id,child_session,started_at,ended_at,name) VALUES (?,?,?,?,?,?)`;
const launchRoleInsert = `INSERT INTO agent_work_launch_roles
  (host,session_id,child_session,role) VALUES (?,?,?,?)`;
const insertStatements = [
  activityInsert,
  deliveryInsert,
  launchInsert,
  launchRoleInsert,
  launchKindInsert,
];
const rowsPerChunk = 4096;

type Chunk = { table: number; rows: Uint8Array<ArrayBuffer> };

export interface AgentWorkPartData {
  chunks: Chunk[];
  keyCount: number;
  rowCount: number;
}

/** Keeps a prefix of complete sessions or quarters within the learned write size. */
export function trimAgentWorkPart<T extends number | string>(
  data: AgentWorkPartData,
  order: readonly T[],
  rowLimit: number,
  unit: "session" | "quarter"
) {
  if (data.rowCount <= rowLimit || order.length <= 1) return { data, kept: order.length };
  const decoder = new TextDecoder();
  const decoded = data.chunks.map(({ table, rows }) => ({
    table,
    rows: JSON.parse(decoder.decode(Bun.gunzipSync(rows))) as SQLQueryBindings[][],
  }));
  const launchTimes = new Map<string, number>();
  if (unit === "quarter") {
    for (const chunk of decoded) {
      if (chunk.table !== 2) continue;
      for (const [host, session, child, at] of chunk.rows)
        launchTimes.set(JSON.stringify([host, session, child]), Number(at));
    }
  }
  const identify = (table: number, [host, session, third, fourth]: SQLQueryBindings[]) => {
    if (unit === "session") return sessionKey(String(host), String(session));
    const at =
      table < 2
        ? Number(third)
        : table === 2
          ? Number(fourth)
          : launchTimes.get(JSON.stringify([host, session, third]));
    if (at === undefined) throw new Error("Agent work launch metadata is missing its launch.");
    return Math.floor(at / agentWorkQuarterMs) * agentWorkQuarterMs;
  };
  const counts = new Map<number | string, number>();
  for (const { table, rows } of decoded) {
    for (const row of rows) {
      const key = identify(table, row);
      counts.set(key, (counts.get(key) ?? 0) + 1);
    }
  }
  let kept = 0;
  let rowCount = 0;
  for (const key of order) {
    const next = rowCount + (counts.get(key) ?? 0);
    if (kept > 0 && next > rowLimit) break;
    kept++;
    rowCount = next;
  }
  if (kept === order.length) return { data, kept };
  const selected = new Set<number | string>(order.slice(0, kept));
  const chunks = decoded.flatMap(({ table, rows }) => {
    const retained = rows.filter((row) => selected.has(identify(table, row)));
    return retained.length === 0 ? [] : [{ table, rows: Bun.gzipSync(JSON.stringify(retained)) }];
  });
  return { data: { ...data, chunks, rowCount }, kept };
}

async function collectRows(
  partitions: Iterator<AsyncIterable<QuarterRow>>,
  sessions: ReadonlyMap<string, AgentWorkSession>,
  peerHosts: ReadonlyMap<string, string[]>,
  signal: AbortSignal
) {
  const chunks: Chunk[] = [];
  let rowCount = 0;
  let failed = false;
  const collect = async () => {
    const pending: SQLQueryBindings[][][] = insertStatements.map(() => []);
    const append = (table: number, bindings: SQLQueryBindings[]) => {
      const rows = pending[table];
      if (!rows) throw new Error("Invalid Agent work table index.");
      rows.push(bindings);
      rowCount++;
      if (rows.length === rowsPerChunk) {
        chunks.push({ table, rows: Bun.gzipSync(JSON.stringify(rows)) });
        rows.length = 0;
      }
    };
    try {
      while (!failed) {
        signal.throwIfAborted();
        const next = partitions.next();
        if (next.done) break;
        for await (const row of next.value) {
          if (failed) break;
          if ("childSession" in row) {
            if (!sessions.has(sessionKey(row.host, row.sessionId))) continue;
            append(2, [row.host, row.sessionId, row.childSession, row.at, row.endedAt, row.name]);
            if (row.role) append(3, [row.host, row.sessionId, row.childSession, row.role]);
            if (row.agentKind)
              append(4, [row.host, row.sessionId, row.childSession, row.agentKind]);
          } else if (row.kind === "message") {
            const candidates = row.peerSession ? peerHosts.get(row.peerSession) : undefined;
            const peerHost = candidates?.length === 1 ? (candidates[0] ?? null) : null;
            append(1, [
              row.host,
              row.sessionId,
              row.bucketAt,
              row.name,
              row.channel,
              row.count,
              row.peerSession,
              peerHost,
              row.firstAt,
              row.lastAt,
            ]);
          } else {
            append(0, [
              row.host,
              row.sessionId,
              row.bucketAt,
              row.kind,
              row.name,
              row.count,
              row.timed,
              row.durationMs,
              row.outputTokens,
              row.firstAt,
              row.lastAt,
            ]);
          }
        }
      }
      for (const [table, rows] of pending.entries())
        if (rows.length > 0) chunks.push({ table, rows: Bun.gzipSync(JSON.stringify(rows)) });
    } catch (failure) {
      failed = true;
      throw failure;
    }
  };
  const reads = await Promise.allSettled(Array.from({ length: 4 }, collect));
  const refused = reads.find((result) => result.status === "rejected");
  if (refused) throw refused.reason;
  signal.throwIfAborted();
  return { chunks, rowCount };
}

function insertChunks(db: Database, chunks: readonly Chunk[], warm: boolean) {
  const statements = new Map<number, Statement<unknown, SQLQueryBindings[]>>();
  const decoder = new TextDecoder();
  for (const { table, rows } of chunks) {
    let insert = statements.get(table);
    if (!insert) {
      const sql = insertStatements[table];
      if (!sql) throw new Error("Invalid Agent work table index.");
      insert = db.query(warm ? warmInsert(sql) : sql);
      statements.set(table, insert);
    }
    const batch = JSON.parse(decoder.decode(Bun.gunzipSync(rows))) as SQLQueryBindings[][];
    for (const row of batch) insert.run(...row);
  }
}

/** Reads native facts for one part while retaining the full replay identity window. */
export async function prepareAgentWorkPart(
  store: StoreReader,
  cut: ReadCut,
  range: { from: number; to: number },
  sessions: ReadonlyMap<string, AgentWorkSession>,
  peerHosts: ReadonlyMap<string, string[]>,
  signal: AbortSignal
): Promise<AgentWorkPartData> {
  const selected = new Map<string, AgentWorkSession>();
  for await (const pair of readAgentWorkQuarterKeys(
    store,
    { ...cut, ...range },
    [...sessions.values()],
    signal
  ))
    selected.set(sessionKey(...pair), pair);
  const partitions = (function* (): Generator<AsyncIterable<QuarterRow>> {
    for (const keys of Map.groupBy(selected.values(), ([host]) => host).values()) {
      for (let offset = 0; offset < keys.length; offset += 256) {
        const batch = keys.slice(offset, offset + 256);
        yield readAgentWork(store, { ...cut, to: range.to }, batch, signal, {
          bucketFrom: range.from,
        });
        yield readSubagentWork(store, { ...cut, ...range }, batch, signal);
      }
    }
  })();
  return {
    ...(await collectRows(partitions, sessions, peerHosts, signal)),
    keyCount: selected.size,
  };
}

/** Re-reads known dirty keys across their published coverage without an hour-by-hour scan. */
export async function prepareAgentWorkRevisions(
  store: StoreReader,
  cut: ReadCut,
  covered: readonly { from: number; to: number }[],
  affected: ReadonlyMap<string, AgentWorkSession>,
  sessions: ReadonlyMap<string, AgentWorkSession>,
  peerHosts: ReadonlyMap<string, string[]>,
  signal: AbortSignal
): Promise<AgentWorkPartData> {
  const from = covered[0]?.from;
  const to = covered.at(-1)?.to;
  if (from === undefined || to === undefined) return { chunks: [], keyCount: 0, rowCount: 0 };
  const selected = [...affected].flatMap(([key, pair]) => (sessions.has(key) ? [pair] : []));
  async function* restrict(rows: AsyncIterable<QuarterRow>) {
    for await (const row of rows) {
      const at = "childSession" in row ? row.at : row.bucketAt;
      if (covered.some((range) => range.from <= at && at < range.to)) yield row;
    }
  }
  const partitions = (function* (): Generator<AsyncIterable<QuarterRow>> {
    for (const keys of Map.groupBy(selected, ([host]) => host).values()) {
      for (let offset = 0; offset < keys.length; offset += 256) {
        const batch = keys.slice(offset, offset + 256);
        yield restrict(readAgentWork(store, { ...cut, to }, batch, signal, { bucketFrom: from }));
        yield restrict(readSubagentWork(store, { ...cut, from, to }, batch, signal));
      }
    }
  })();
  return {
    ...(await collectRows(partitions, sessions, peerHosts, signal)),
    keyCount: selected.length,
  };
}

/** Stages and publishes replacement facts, recording the affected summary quarters. */
export function publishAgentWorkParts(
  db: Database,
  generation: string,
  scope: WarmScope,
  chunks: readonly Chunk[],
  peerHosts: ReadonlyMap<string, string[]>
) {
  stageWarmScope(db, scope);
  insertChunks(db, chunks, true);
  publishWarmScope(db, generation, scope, peerHosts);
}

async function prepare(
  store: StoreReader,
  cut: ReadCut,
  sessions: Map<string, AgentWorkSession>,
  previous: Published | null,
  changed: readonly AgentWorkSession[],
  signal: AbortSignal,
  readDb?: Database
): Promise<WriteGeneration> {
  signal.throwIfAborted();
  const window = completeCut(cut);
  const peerHosts = sessionHosts(sessions.values());
  const dirty = indexKeys(changed);
  const factStarts = new Map<string, number>();
  const launchStarts = new Map<string, number>();
  const children = new Map<string, AgentWorkSession>();
  const peerChanges = new Set<string>();
  const changeFact = (host: string, sessionId: string, at: number) => {
    const key = sessionKey(host, sessionId);
    const bucket = Math.floor(at / agentWorkQuarterMs) * agentWorkQuarterMs;
    factStarts.set(key, Math.max(window.from, Math.min(bucket, factStarts.get(key) ?? Infinity)));
    dirty.set(key, [host, sessionId]);
  };
  if (previous) {
    for (const [key, pair] of previous.sessions) {
      if (sessions.has(key)) continue;
      changeFact(...pair, window.from);
      peerChanges.add(pair[1]);
      launchStarts.set(key, window.from);
    }
    for (const [key, pair] of sessions) {
      if (previous.sessions.has(key)) continue;
      changeFact(...pair, window.from);
      peerChanges.add(pair[1]);
      launchStarts.set(key, window.from);
    }
    const cases = indexKeys(changed);
    for await (const { host, sessionId } of readAgentWorkResets(
      store,
      window,
      [...new Set(Array.from(sessions.values(), ([host]) => host))],
      signal
    )) {
      const key = sessionKey(host, sessionId);
      if (sessions.has(key)) {
        changeFact(host, sessionId, window.from);
      }
      if (dirty.has(key) || previous.sessions.has(key)) {
        children.set(key, [host, sessionId]);
        cases.delete(key);
      }
    }
    if (window.from < window.to) {
      for await (const change of readAgentWorkChanges(store, window, [...cases.values()], signal)) {
        const { host, sessionId, earliestAt, wholeSession, launchTouched } = change;
        const key = sessionKey(host, sessionId);
        if (sessions.has(key) && (wholeSession || earliestAt !== null))
          changeFact(host, sessionId, wholeSession ? window.from : (earliestAt ?? window.from));
        if (launchTouched) children.set(key, [host, sessionId]);
      }
      if (window.from > previous.completeFrom) {
        const possible = readDb ? retiredDeliveryKeys(readDb, window.from) : [...sessions.values()];
        const keys = possible.filter(([host, id]) => {
          const key = sessionKey(host, id);
          return sessions.has(key) && factStarts.get(key) !== window.from;
        });
        for await (const { host, sessionId, earliestAt } of readAgentWorkExpiredReplays(
          store,
          window,
          keys,
          previous.completeFrom,
          signal
        ))
          changeFact(host, sessionId, earliestAt);
      }
      if (window.to > previous.completeTo) {
        const start = Math.max(window.from, previous.completeTo);
        for await (const [host, id] of readAgentWorkQuarterKeys(
          store,
          { ...window, from: start, observedAt: previous.observedAt },
          [...sessions.values()],
          signal
        )) {
          const key = sessionKey(host, id);
          changeFact(host, id, start);
          if (!launchStarts.has(key)) launchStarts.set(key, start);
        }
      }
    }
  }
  const warmScope: WarmScope | null = previous
    ? {
        from: window.from,
        sessions: [...dirty.values()],
        children: [...children.values()],
        peerChanges,
        facts: [...factStarts].flatMap(([key, at]) => {
          const pair = dirty.get(key);
          return pair ? [[...pair, at] as const] : [];
        }),
        launches: [...launchStarts].flatMap(([key, at]) => {
          const pair = dirty.get(key);
          return pair ? [[...pair, at] as const] : [];
        }),
      }
    : null;
  const taskSizes = 256;
  const partitions = (function* (): Generator<AsyncIterable<QuarterRow>> {
    if (window.from >= window.to) return;
    if (!warmScope) {
      const keys = [...sessions.values()];
      for (let offset = 0; offset < keys.length; offset += taskSizes) {
        const batch = keys.slice(offset, offset + taskSizes);
        yield readAgentWork(store, window, batch, signal);
        yield readSubagentWork(store, window, batch, signal);
      }
      return;
    }
    const factKeys = warmScope.facts.flatMap(([host, id]) =>
      sessions.has(sessionKey(host, id)) ? [[host, id] as const] : []
    );
    for (let offset = 0; offset < factKeys.length; offset += taskSizes)
      yield readAgentWork(store, window, factKeys.slice(offset, offset + taskSizes), signal, {
        suffixes: factStarts,
      });
    const parentRanges = new Map<number, AgentWorkSession[]>();
    for (const [host, id, from] of warmScope.launches) {
      if (!sessions.has(sessionKey(host, id))) continue;
      const parents = parentRanges.get(from);
      if (parents) parents.push([host, id]);
      else parentRanges.set(from, [[host, id]]);
    }
    for (const [from, parents] of parentRanges)
      for (let offset = 0; offset < parents.length; offset += taskSizes)
        yield readSubagentWork(
          store,
          { ...window, from },
          parents.slice(offset, offset + taskSizes),
          signal
        );
    const changedLaunches = async function* (keys: readonly AgentWorkSession[]) {
      for await (const row of readAgentWorkChangedLaunches(store, window, keys, signal)) {
        const from = launchStarts.get(sessionKey(row.host, row.sessionId));
        if (from === undefined || row.at < from) yield row;
      }
    };
    for (let offset = 0; offset < warmScope.children.length; offset += taskSizes)
      yield changedLaunches(warmScope.children.slice(offset, offset + taskSizes));
  })();
  const { chunks } = await collectRows(partitions, sessions, peerHosts, signal);

  return (db, id) => {
    if (previous && warmScope) {
      const current = db
        .query<{ id: string }, [string, string]>(`SELECT a.id FROM agent_work_generation a
        WHERE a.id = ?1 AND a.buckets_id = ?1 AND a.complete_from IS NOT NULL
          AND EXISTS (SELECT 1 FROM generation g WHERE g.id IN (?1, ?2))`)
        .get(previous.id, id);
      if (current?.id !== previous.id)
        throw new Error("The published Agent work generation changed during refresh.");
      const attributedPeer = db.query(`SELECT 1 FROM agent_work_deliveries
        WHERE peer_session = ? AND peer_host IS NOT NULL LIMIT 1`);
      for (const [peer, candidates] of peerHosts) {
        if (candidates.length > 1 && !peerChanges.has(peer) && attributedPeer.get(peer))
          peerChanges.add(peer);
      }
      stageWarmScope(db, warmScope);
    } else {
      clearWarmScope(db);
      if (hasLaunchKinds(db)) db.run("DELETE FROM agent_work_launch_kinds");
      db.exec(`DELETE FROM agent_work_activity; DELETE FROM agent_work_deliveries; DELETE FROM agent_work_launches;
        DELETE FROM agent_work_launch_roles;
        ${indexes.map((index) => `DROP INDEX ${index.split(" ", 1)[0]};`).join("\n")}`);
    }
    insertChunks(db, chunks, warmScope !== null);
    if (warmScope) {
      publishWarmScope(db, id, warmScope, peerHosts);
    } else {
      attributeDeliveries(db, id, "agent_work_deliveries", peerChanges, peerHosts);
      db.exec(createIndexes);
    }
    db.run("DELETE FROM agent_work_generation");
    db.run(
      `INSERT INTO agent_work_generation (id,buckets_id,complete_from,complete_to,launch_roles_id)
        VALUES (?1,?1,?2,?3,?1)`,
      [id, window.from, window.to]
    );
    return undefined;
  };
}

/** Keeps the complete-copy path available for storage parity fixtures. */
export function refresh(store: StoreReader, modelPath?: string): readonly [AgentWorkStep] {
  return [
    {
      surface: "agent-work",
      async prepare(
        cut: ReadCut,
        signal: AbortSignal,
        inputs?: AgentWorkKeys | SurfaceStepContext,
        readDb?: Database
      ) {
        const context = inputs && "db" in inputs ? inputs : null;
        const keys = inputs && "db" in inputs ? inputs.inputs : inputs;
        if (!keys) return () => undefined;
        using opened =
          context || readDb || !modelPath ? undefined : new Database(modelPath, { readonly: true });
        const db = context?.db ?? readDb ?? opened;
        const preceding =
          db && keys.previousGeneration ? savedPublication(db, keys.previousGeneration) : null;
        const previous =
          preceding &&
          preceding.observedAt === cut.previous &&
          (keys.previousTo === undefined || preceding.to === keys.previousTo) &&
          cut.from >= preceding.from &&
          cut.from <= preceding.to &&
          cut.to >= preceding.to
            ? preceding
            : null;
        return await prepare(
          store,
          cut,
          indexKeys(keys.allSessions),
          previous,
          keys.changedSessions,
          signal,
          db
        );
      },
    },
  ];
}
