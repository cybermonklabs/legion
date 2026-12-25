import type { Migration, RefreshStep, WriteGeneration } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import {
  type AgentWorkEvent,
  type AgentWorkKeys,
  type AgentWorkSession,
  readAgentWork,
  readAgentWorkChanges,
  readAgentWorkParents,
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

function indexKeys(keys: readonly AgentWorkSession[]) {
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

const rowsPerChunk = 512;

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
    for (const [key, pair] of sessions) {
      if (previous.sessions.has(key)) continue;
      dirty.set(key, pair);
      peerChanges.add(pair[1]);
    }
    for await (const [host, id] of readAgentWorkChanges(
      store,
      cut,
      [...sessions.values()],
      previous.to,
      signal
    ))
      dirty.set(sessionKey(host, id), [host, id]);
  }
  const keys = previous
    ? [...dirty].flatMap(([key, session]) => (sessions.has(key) ? [session] : []))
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
    const pending: AgentWorkEvent[] = [];
    try {
      while (!failed) {
        const next = partitions.next();
        if (next.done) break;
        for await (const event of next.value) {
          if (failed) break;
          pending.push(event);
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
  const reads = await Promise.allSettled(Array.from({ length: 4 }, collect));
  const refused = reads.find((result) => result.status === "rejected");
  if (refused) throw refused.reason;
  signal.throwIfAborted();

  return (db, id) => {
    if (previous) {
      const current = db
        .query<{ id: string }, []>(`SELECT g.id FROM generation g
        JOIN agent_work_generation a ON a.id = g.id`)
        .get();
      if (current?.id !== previous.id)
        throw new Error("The published Agent work generation changed during refresh.");
      db.run("DELETE FROM agent_work_events WHERE at < ? OR at >= ?", [cut.from, cut.to]);
      const remove = db.query(
        "DELETE FROM agent_work_events WHERE host = ? AND session_id = ? AND kind != 'subagent'"
      );
      const removeChild = db.query(
        "DELETE FROM agent_work_events WHERE peer_host = ? AND peer_session = ? AND kind = 'subagent'"
      );
      for (const [host, session] of dirty.values()) {
        remove.run(host, session);
        removeChild.run(host, session);
      }
      const removeLaunches = db.query(
        "DELETE FROM agent_work_events WHERE host = ? AND session_id = ? AND kind = 'subagent'"
      );
      for (const [host, session] of parents.values()) removeLaunches.run(host, session);
      for (const [key, pair] of previous.sessions) {
        if (!sessions.has(key)) removeLaunches.run(...pair);
      }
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
      (host, session_id, at, id, kind, name, detail, duration_ms, output_tokens, peer_session, peer_host,
       channel, result, before_at, before_text, after_at, after_text)
      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
      ON CONFLICT(host, session_id, at, id) DO NOTHING`);
    const decoder = new TextDecoder();
    for (const chunk of chunks) {
      const records = JSON.parse(decoder.decode(Bun.gunzipSync(chunk))) as AgentWorkEvent[];
      for (const event of records) {
        const candidates = event.peerSession ? hosts.get(event.peerSession) : undefined;
        const peerHost =
          event.peerHost ??
          (candidates?.includes(event.host)
            ? event.host
            : candidates?.length === 1
              ? (candidates[0] ?? null)
              : null);
        const before = event.beforeAt != null && event.beforeAt >= cut.from;
        const after = event.afterAt != null && event.afterAt < cut.to;
        insert.run(
          event.host,
          event.sessionId,
          event.at,
          event.id,
          event.kind,
          event.name,
          event.detail ?? null,
          event.durationMs ?? null,
          event.outputTokens ?? null,
          event.peerSession ?? null,
          peerHost,
          event.channel ?? null,
          event.result ?? null,
          before ? (event.beforeAt ?? null) : null,
          before ? (event.beforeText ?? null) : null,
          after ? (event.afterAt ?? null) : null,
          after ? (event.afterText ?? null) : null
        );
      }
    }
    if (previous && cut.from > previous.from) {
      db.run(
        `UPDATE agent_work_events SET before_at = NULL, before_text = NULL
        WHERE kind = 'compaction' AND before_at < ?`,
        [cut.from]
      );
    }
    db.run("DELETE FROM agent_work_generation");
    db.run("INSERT INTO agent_work_generation VALUES (?)", [id]);
    return undefined;
  };
}

/** Prepares a full keyed copy of Agent work for publication with a model generation. */
export function prepareAgentWork(
  store: StoreReader,
  cut: ReadCut,
  keys: AgentWorkKeys,
  signal: AbortSignal
): Promise<WriteGeneration> {
  return prepare(store, cut, indexKeys(keys.allSessions), null, [], signal);
}

/** Prepares Agent work from the session keys supplied by the model writer. */
export function refresh(store: StoreReader): readonly [AgentWorkStep] {
  let published: Published | null = null;
  return [
    {
      async prepare(cut: ReadCut, signal: AbortSignal, keys?: AgentWorkKeys) {
        if (keys === undefined) {
          published = null;
          return () => undefined;
        }
        const sessions = indexKeys(keys.allSessions);
        const previous =
          published &&
          published.observedAt === cut.previous &&
          (keys.previousGeneration === undefined || published.id === keys.previousGeneration) &&
          (keys.previousTo === undefined || published.to === keys.previousTo) &&
          cut.from >= published.from &&
          cut.from <= published.to &&
          cut.to >= published.to
            ? published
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
