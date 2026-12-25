import { Database, type SQLQueryBindings } from "bun:sqlite";
import type { Migration, RefreshStep, WriteGeneration } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import { attributeDeliveries } from "./attribution";
import {
  type AgentWorkAggregate,
  type AgentWorkKeys,
  type AgentWorkLaunch,
  type AgentWorkSession,
  agentWorkQuarterMs,
  readAgentWork,
  readAgentWorkParents,
  readAgentWorkQuarterKeys,
  readAgentWorkUsageChanges,
  readSubagentWork,
  sessionKey,
} from "./source";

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
];

type QuarterRow = AgentWorkAggregate | AgentWorkLaunch;
type AgentWorkStep = RefreshStep & {
  prepare(cut: ReadCut, signal: AbortSignal, keys?: AgentWorkKeys): Promise<WriteGeneration>;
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

function indexKeys(keys: Iterable<AgentWorkSession>) {
  const sessions = new Map<string, AgentWorkSession>();
  for (const [host, id] of keys) {
    if (!host || !id) throw new Error("Agent work requires nonempty host and session keys.");
    sessions.set(sessionKey(host, id), [host, id]);
  }
  return sessions;
}

function sessionHosts(sessions: Iterable<AgentWorkSession>) {
  const hosts = new Map<string, string[]>();
  for (const [host, id] of sessions) {
    const existing = hosts.get(id);
    if (existing) existing.push(host);
    else hosts.set(id, [host]);
  }
  return hosts;
}

function savedPublication(path: string, id: string): Published | null {
  using db = new Database(path, { readonly: true });
  db.run("PRAGMA busy_timeout = 5000");
  return db.transaction(() => {
    const saved = db
      .query<
        Omit<Published, "sessions">,
        [string]
      >(`SELECT g.id, g.start_at AS "from", g.end_at AS "to",
      g.observed_at AS observedAt, a.complete_from AS completeFrom, a.complete_to AS completeTo
      FROM generation g JOIN agent_work_generation a ON a.id = g.id AND a.buckets_id = g.id
      WHERE g.id = ? AND a.complete_from IS NOT NULL AND a.complete_to IS NOT NULL`)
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

function retiredDeliveryKeys(path: string, from: number): AgentWorkSession[] {
  using db = new Database(path, { readonly: true });
  db.run("PRAGMA busy_timeout = 5000");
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

function completeCut(cut: ReadCut) {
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
const launchInsert = `INSERT INTO agent_work_launches(host,session_id,child_session,started_at,ended_at,name)
  VALUES (?,?,?,?,?,?)`;
const insertStatements = [activityInsert, deliveryInsert, launchInsert];
const rowsPerChunk = 4096;

async function prepare(
  store: StoreReader,
  cut: ReadCut,
  sessions: Map<string, AgentWorkSession>,
  previous: Published | null,
  changed: readonly AgentWorkSession[],
  signal: AbortSignal,
  modelPath?: string
): Promise<WriteGeneration> {
  signal.throwIfAborted();
  const window = completeCut(cut);
  const hosts = sessionHosts(sessions.values());
  const dirty = indexKeys(changed);
  const peerChanges = new Set<string>();
  const tail = new Map<string, AgentWorkSession>();
  if (previous) {
    for (const [key, pair] of previous.sessions) {
      if (sessions.has(key)) continue;
      dirty.set(key, pair);
      peerChanges.add(pair[1]);
    }
    for (const [key, pair] of sessions) {
      if (previous.sessions.has(key)) continue;
      dirty.set(key, pair);
      peerChanges.add(pair[1]);
    }
    for await (const [host, id] of readAgentWorkUsageChanges(
      store,
      window,
      [...sessions.values()],
      signal
    ))
      dirty.set(sessionKey(host, id), [host, id]);
    if (window.from > previous.completeFrom) {
      const retired = modelPath
        ? retiredDeliveryKeys(modelPath, window.from)
        : await Array.fromAsync(
            readAgentWorkQuarterKeys(
              store,
              { ...window, from: previous.completeFrom, to: window.from },
              [...sessions.values()],
              signal,
              true
            )
          );
      for (const [host, id] of retired) {
        const key = sessionKey(host, id);
        if (sessions.has(key)) dirty.set(key, [host, id]);
      }
    }
    if (window.to > previous.completeTo) {
      const waiting = [...sessions].flatMap(([key, pair]) => (dirty.has(key) ? [] : [pair]));
      for await (const [host, id] of readAgentWorkQuarterKeys(
        store,
        { ...window, from: Math.max(window.from, previous.completeTo) },
        waiting,
        signal
      ))
        tail.set(sessionKey(host, id), [host, id]);
    }
  }
  const refreshKeys = previous
    ? [...dirty].flatMap(([key, pair]) => (sessions.has(key) ? [pair] : []))
    : [...sessions.values()];
  const parents = indexKeys(refreshKeys);
  const tailParents = [...tail.values()];
  if (previous && window.from < window.to) {
    for await (const [host, id] of readAgentWorkParents(
      store,
      window,
      [...dirty.values()],
      signal
    )) {
      const key = sessionKey(host, id);
      if (sessions.has(key)) {
        parents.set(key, [host, id]);
      }
    }
  }
  const taskSizes = 256;
  const partitions = (function* (): Generator<AsyncIterable<QuarterRow>> {
    if (window.from >= window.to) return;
    const parentKeys = [...parents.values()];
    for (
      let offset = 0;
      offset < Math.max(refreshKeys.length, parentKeys.length);
      offset += taskSizes
    ) {
      if (offset < refreshKeys.length)
        yield readAgentWork(store, window, refreshKeys.slice(offset, offset + taskSizes), signal);
      if (offset < parentKeys.length)
        yield readSubagentWork(store, window, parentKeys.slice(offset, offset + taskSizes), signal);
    }
    if (!previous || (tail.size === 0 && tailParents.length === 0)) return;
    const start = Math.max(window.from, previous.completeTo);
    const tailKeys = [...tail.values()];
    const newParents = tailParents.filter(([host, id]) => !parents.has(sessionKey(host, id)));
    for (
      let offset = 0;
      offset < Math.max(tailKeys.length, newParents.length);
      offset += taskSizes
    ) {
      const slice = tailKeys.slice(offset, offset + taskSizes);
      if (slice.length) yield readAgentWork(store, window, slice, signal, { bucketFrom: start });
      const launchSlice = newParents.slice(offset, offset + taskSizes);
      if (launchSlice.length)
        yield readSubagentWork(store, { ...window, from: start }, launchSlice, signal);
    }
  })();
  const chunks: Array<{ table: number; rows: Uint8Array<ArrayBuffer> }> = [];
  let failed = false;
  const collect = async () => {
    const pending: SQLQueryBindings[][][] = [[], [], []];
    const append = (table: number, bindings: SQLQueryBindings[]) => {
      const rows = pending[table];
      if (!rows) throw new Error("Invalid Agent work table index.");
      rows.push(bindings);
      if (rows.length === rowsPerChunk) {
        chunks.push({ table, rows: Bun.gzipSync(JSON.stringify(rows)) });
        rows.length = 0;
      }
    };
    try {
      while (!failed) {
        const next = partitions.next();
        if (next.done) break;
        for await (const row of next.value) {
          if (failed) break;
          if ("childSession" in row) {
            append(2, [row.host, row.sessionId, row.childSession, row.at, row.endedAt, row.name]);
          } else if (row.kind === "message") {
            const candidates = row.peerSession ? hosts.get(row.peerSession) : undefined;
            const peerHost = candidates?.includes(row.host)
              ? row.host
              : candidates?.length === 1
                ? (candidates[0] ?? null)
                : null;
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

  return (db, id) => {
    if (previous) {
      const current = db
        .query<{ id: string }, []>(`SELECT g.id FROM generation g
        JOIN agent_work_generation a ON a.id = g.id AND a.buckets_id = g.id AND a.complete_from IS NOT NULL`)
        .get();
      if (current?.id !== previous.id)
        throw new Error("The published Agent work generation changed during refresh.");
      db.run("DELETE FROM agent_work_activity WHERE bucket_at < ?", [window.from]);
      db.run("DELETE FROM agent_work_deliveries WHERE bucket_at < ?", [window.from]);
      db.run("DELETE FROM agent_work_launches WHERE started_at < ?", [window.from]);
      const removeActivity = db.query(
        "DELETE FROM agent_work_activity WHERE host = ? AND session_id = ?"
      );
      const removeDelivery = db.query(
        "DELETE FROM agent_work_deliveries WHERE host = ? AND session_id = ?"
      );
      const removeLaunches = db.query(
        "DELETE FROM agent_work_launches WHERE host = ? AND session_id = ?"
      );
      const removeChild = db.query(
        "DELETE FROM agent_work_launches WHERE host = ? AND child_session = ?"
      );
      for (const [key, pair] of dirty) {
        removeActivity.run(...pair);
        removeDelivery.run(...pair);
        if (!sessions.has(key)) removeLaunches.run(...pair);
        removeChild.run(...pair);
      }
      for (const pair of parents.values()) removeLaunches.run(...pair);
    } else {
      db.exec(`DELETE FROM agent_work_activity; DELETE FROM agent_work_deliveries; DELETE FROM agent_work_launches;
        ${indexes.map((index) => `DROP INDEX ${index.split(" ", 1)[0]};`).join("\n")}`);
    }
    const statements = insertStatements.map((sql) => db.query(sql));
    const decoder = new TextDecoder();
    for (const { table, rows } of chunks) {
      const insert = statements[table];
      if (!insert) throw new Error("Invalid Agent work table index.");
      const batch = JSON.parse(decoder.decode(Bun.gunzipSync(rows))) as SQLQueryBindings[][];
      for (const row of batch) insert.run(...row);
    }
    attributeDeliveries(
      db,
      previous ? [...dirty.values(), ...tail.values()] : null,
      peerChanges,
      hosts
    );
    if (!previous) db.exec(createIndexes);
    db.run("DELETE FROM agent_work_generation");
    db.run(
      "INSERT INTO agent_work_generation (id,buckets_id,complete_from,complete_to) VALUES (?,?,?,?)",
      [id, id, window.from, window.to]
    );
    return undefined;
  };
}

/** Prepares a complete keyed copy of Agent work for publication with a core generation. */
export function prepareAgentWork(
  store: StoreReader,
  cut: ReadCut,
  keys: AgentWorkKeys,
  signal: AbortSignal
) {
  return prepare(store, cut, indexKeys(keys.allSessions), null, [], signal);
}

/** Prepares Agent work from the session keys supplied by the model writer. */
export function refresh(
  store: StoreReader,
  modelPath = process.env.ACTIVITY_DB_PATH
): readonly [AgentWorkStep] {
  let published: Published | null = null;
  return [
    {
      async prepare(cut: ReadCut, signal: AbortSignal, keys?: AgentWorkKeys) {
        if (keys === undefined) {
          published = null;
          return () => undefined;
        }
        const sessions = indexKeys(keys.allSessions);
        const preceding =
          published?.id === keys.previousGeneration || keys.previousGeneration === undefined
            ? published
            : modelPath && keys.previousGeneration
              ? savedPublication(modelPath, keys.previousGeneration)
              : null;
        const previous =
          preceding &&
          preceding.observedAt === cut.previous &&
          (keys.previousTo === undefined || preceding.to === keys.previousTo) &&
          cut.from >= preceding.from &&
          cut.from <= preceding.to &&
          cut.to >= preceding.to
            ? preceding
            : null;
        const write = await prepare(
          store,
          cut,
          sessions,
          previous,
          keys.changedSessions,
          signal,
          modelPath
        );
        return (db, id) => {
          published = null;
          write(db, id);
          const window = completeCut(cut);
          published = {
            id,
            from: cut.from,
            to: cut.to,
            observedAt: window.observedAt,
            completeFrom: window.from,
            completeTo: window.to,
            sessions,
          };
          return undefined;
        };
      },
    },
  ];
}
