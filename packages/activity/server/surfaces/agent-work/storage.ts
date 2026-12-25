import { Database } from "bun:sqlite";
import type { Migration, RefreshStep, WriteGeneration } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import {
  type AgentWorkKeys,
  type AgentWorkSession,
  readAgentWork,
  readAgentWorkParents,
  readAgentWorkUsageChanges,
  readSubagentWork,
  sessionKey,
} from "./source";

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
];

type AgentWorkStep = RefreshStep & {
  prepare(cut: ReadCut, signal: AbortSignal, keys?: AgentWorkKeys): Promise<WriteGeneration>;
};
type Published = {
  id: string;
  from: number;
  to: number;
  observedAt: number;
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
      .query<Omit<Published, "sessions">, [string]>(`SELECT g.id, g.start_at AS "from",
      g.end_at AS "to", g.observed_at AS observedAt FROM generation g JOIN agent_work_generation a
      ON a.id = g.id AND a.buckets_id = g.id WHERE g.id = ?`)
      .get(id);
    if (!saved) return null;
    const sessions = db
      .query<{ host: string; session_id: string }, []>(`SELECT host, session_id FROM memberships
      UNION SELECT host, session_id FROM experiment_memberships`)
      .all();
    return {
      ...saved,
      sessions: indexKeys(sessions.map(({ host, session_id }) => [host, session_id])),
    };
  })();
}

const minute = 60_000;
const minuteOfEvent = `e.at - ((e.at % ${minute} + ${minute}) % ${minute})`;
const bucketInsert = `INSERT INTO agent_work_buckets SELECT e.host, e.session_id, ${minuteOfEvent} AS bucket_at,
  e.kind, e.name, count(*), count(e.duration_ms), sum(e.duration_ms), sum(e.output_tokens)`;
const bucketGroup = "GROUP BY e.host, e.session_id, bucket_at, e.kind, e.name";

function replaceBuckets(db: Database, cut: ReadCut, previous: Published | null) {
  if (!previous) {
    db.run("DELETE FROM agent_work_buckets");
    db.run(`${bucketInsert} FROM agent_work_events e ${bucketGroup}`);
    return;
  }
  const edge = Math.floor(cut.from / minute) * minute;
  if (cut.from > previous.from)
    db.run("DELETE FROM agent_work_buckets WHERE bucket_at < ?", [edge]);
  db.run(
    `DELETE FROM agent_work_buckets WHERE (host, session_id) IN (SELECT host, session_id FROM agent_work_dirty)`
  );
  db.run(
    `${bucketInsert} FROM agent_work_dirty d CROSS JOIN agent_work_events e USING (host, session_id) ${bucketGroup}`
  );
  if (cut.from > previous.from && cut.from > edge) {
    db.run(
      `DELETE FROM agent_work_buckets WHERE bucket_at = ? AND (host, session_id) IN (
      SELECT host, session_id FROM agent_work_edge EXCEPT SELECT host, session_id FROM agent_work_dirty)`,
      [edge]
    );
    db.run(
      `${bucketInsert} FROM (SELECT host, session_id FROM agent_work_edge
      EXCEPT SELECT host, session_id FROM agent_work_dirty) d CROSS JOIN agent_work_events e
      USING (host, session_id) WHERE e.at >= ? AND e.at < ? ${bucketGroup}`,
      [cut.from, edge + minute]
    );
  }
}

const rowsPerChunk = 4096;
const partitionsPerRefresh = 4;

async function prepare(
  store: StoreReader,
  cut: ReadCut,
  sessions: Map<string, AgentWorkSession>,
  previous: Published | null,
  changed: readonly AgentWorkSession[],
  signal: AbortSignal
): Promise<WriteGeneration> {
  signal.throwIfAborted();
  const hosts = sessionHosts(sessions.values());
  const dirty = indexKeys(changed);
  const peerChanges = new Set<string>();
  if (previous) {
    for (const [key, pair] of previous.sessions) {
      if (sessions.has(key)) continue;
      dirty.set(key, pair);
      peerChanges.add(pair[1]);
    }
    const untouched: AgentWorkSession[] = [];
    for (const [key, pair] of sessions) {
      if (!previous.sessions.has(key)) {
        dirty.set(key, pair);
        peerChanges.add(pair[1]);
      }
      if (!dirty.has(key)) untouched.push(pair);
    }
    for await (const [host, id] of readAgentWorkUsageChanges(store, cut, untouched, signal))
      dirty.set(sessionKey(host, id), [host, id]);
  }
  const keys = previous
    ? [...dirty.values()].filter(([host, id]) => sessions.has(sessionKey(host, id)))
    : [...sessions.values()];
  const parents = indexKeys(keys);
  if (previous) {
    for await (const [host, id] of readAgentWorkParents(store, cut, [...dirty.values()], signal)) {
      const key = sessionKey(host, id);
      if (sessions.has(key)) parents.set(key, [host, id]);
    }
  }
  const parentKeys = [...parents.values()];
  const partitions = (function* () {
    const size = 256;
    for (let offset = 0; offset < Math.max(keys.length, parentKeys.length); offset += size) {
      if (offset < keys.length)
        yield readAgentWork(store, cut, keys.slice(offset, offset + size), signal);
      if (offset < parentKeys.length)
        yield readSubagentWork(store, cut, parentKeys.slice(offset, offset + size), signal);
    }
  })();
  const chunks: Uint8Array<ArrayBuffer>[] = [];
  let failed = false;
  const collect = async () => {
    const pending: (readonly (string | number | null)[])[] = [];
    try {
      while (!failed) {
        const next = partitions.next();
        if (next.done) break;
        for await (const event of next.value) {
          if (failed) break;
          const candidates = event.peerSession ? hosts.get(event.peerSession) : undefined;
          const peerHost =
            event.peerHost ??
            (candidates?.includes(event.host)
              ? event.host
              : candidates?.length === 1
                ? (candidates[0] ?? null)
                : null);
          pending.push([
            event.host,
            event.sessionId,
            event.at,
            event.id,
            event.kind,
            event.name,
            event.durationMs,
            event.outputTokens,
            event.peerSession,
            peerHost,
            event.channel,
          ]);
          if (pending.length === rowsPerChunk) {
            chunks.push(Bun.gzipSync(JSON.stringify(pending)));
            pending.length = 0;
          }
        }
      }
      if (pending.length > 0) chunks.push(Bun.gzipSync(JSON.stringify(pending)));
    } catch (failure) {
      failed = true;
      throw failure;
    }
  };
  const reads = await Promise.allSettled(Array.from({ length: partitionsPerRefresh }, collect));
  const refused = reads.find((result) => result.status === "rejected");
  if (refused) throw refused.reason;
  signal.throwIfAborted();

  return (db, id) => {
    if (previous) {
      const current = db
        .query<{ id: string }, []>(`SELECT g.id FROM generation g
        JOIN agent_work_generation a ON a.id = g.id AND a.buckets_id = g.id`)
        .get();
      if (current?.id !== previous.id)
        throw new Error("The published Agent work generation changed during refresh.");
      db.exec(`CREATE TEMP TABLE IF NOT EXISTS agent_work_dirty (host TEXT, session_id TEXT, PRIMARY KEY (host, session_id)) WITHOUT ROWID;
        CREATE TEMP TABLE IF NOT EXISTS agent_work_edge (host TEXT, session_id TEXT, PRIMARY KEY (host, session_id)) WITHOUT ROWID;
        DELETE FROM agent_work_dirty; DELETE FROM agent_work_edge;`);
      const addDirty = db.query("INSERT OR IGNORE INTO agent_work_dirty VALUES (?, ?)");
      const removedChildParents = db.query(`INSERT OR IGNORE INTO agent_work_dirty
        SELECT host, session_id FROM agent_work_events WHERE peer_host = ? AND peer_session = ? AND kind = 'subagent'`);
      const edge = Math.floor(cut.from / minute) * minute;
      if (cut.from > previous.from && cut.from > edge)
        db.run(
          `INSERT OR IGNORE INTO agent_work_edge SELECT host, session_id FROM agent_work_events WHERE at >= ? AND at < ?`,
          [edge, cut.from]
        );
      db.run("DELETE FROM agent_work_events WHERE at < ? OR at >= ?", [cut.from, cut.to]);
      const remove = db.query(
        "DELETE FROM agent_work_events WHERE host = ? AND session_id = ? AND kind != 'subagent'"
      );
      const removeChild = db.query(
        "DELETE FROM agent_work_events WHERE peer_host = ? AND peer_session = ? AND kind = 'subagent'"
      );
      for (const [host, session] of dirty.values()) {
        addDirty.run(host, session);
        removedChildParents.run(host, session);
        remove.run(host, session);
        removeChild.run(host, session);
      }
      const removeLaunches = db.query(
        "DELETE FROM agent_work_events WHERE host = ? AND session_id = ? AND kind = 'subagent'"
      );
      for (const [host, session] of parents.values()) {
        addDirty.run(host, session);
        removeLaunches.run(host, session);
      }
      for (const [key, pair] of previous.sessions)
        if (!sessions.has(key)) removeLaunches.run(...pair);
      const resolvePeer = db.query(`UPDATE agent_work_events SET peer_host =
        CASE WHEN host IN (SELECT value FROM json_each(?)) THEN host ELSE ? END
        WHERE kind = 'message' AND peer_session = ?`);
      for (const peer of peerChanges) {
        const candidates = hosts.get(peer) ?? [];
        resolvePeer.run(
          JSON.stringify(candidates),
          candidates.length === 1 ? (candidates[0] ?? null) : null,
          peer
        );
      }
    } else {
      db.run("DELETE FROM agent_work_events");
    }
    const insert = db.query(`INSERT INTO agent_work_events
      (host, session_id, at, id, kind, name, duration_ms, output_tokens, peer_session, peer_host, channel)
      SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]'), json_extract(value, '$[2]'),
        json_extract(value, '$[3]'), json_extract(value, '$[4]'), json_extract(value, '$[5]'),
        json_extract(value, '$[6]'), json_extract(value, '$[7]'), json_extract(value, '$[8]'),
        json_extract(value, '$[9]'), json_extract(value, '$[10]')
      FROM json_each(?) WHERE true ON CONFLICT(host, session_id, at, id) DO NOTHING`);
    const decoder = new TextDecoder();
    for (const chunk of chunks) insert.run(decoder.decode(Bun.gunzipSync(chunk)));
    replaceBuckets(db, cut, previous);
    db.run("DELETE FROM agent_work_generation");
    db.run("INSERT INTO agent_work_generation (id, buckets_id) VALUES (?, ?)", [id, id]);
    return undefined;
  };
}

/** Prepares a full keyed copy of Agent work for publication with a model generation. */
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
        const write = await prepare(store, cut, sessions, previous, keys.changedSessions, signal);
        return (db, id) => {
          published = null;
          write(db, id);
          published = {
            id,
            from: cut.from,
            to: cut.to,
            observedAt: cut.observedAt ?? cut.to,
            sessions,
          };
          return undefined;
        };
      },
    },
  ];
}
