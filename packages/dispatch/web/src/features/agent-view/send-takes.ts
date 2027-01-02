import { AGENT_STREAM_LIMITS } from "@legion/contracts/agent-stream";

import { entryNames, pageStorage, readEntry, removeEntry, shape } from "../writes/tab-storage";
import type { StreamPosition } from "./conversation";

const KEPT_TAKES = AGENT_STREAM_LIMITS.historyMessages;

const ENTRY_PREFIX = "dispatch.agents.takes:";

const keptShape = shape.record({
  login: shape.string,
  sessionId: shape.string,
  takes: shape.array(
    shape.record({
      messageId: shape.string,
      position: shape.record({ at: shape.number, id: shape.string }),
    })
  ),
  version: shape.oneOf(2),
});

export type SendTake = Pick<StreamPosition, "at" | "id">;

export interface SendTakes {
  readonly positions: ReadonlyMap<string, SendTake>;
  readonly remember: (
    observed: ReadonlyMap<string, SendTake>,
    unread: ReadonlyMap<string, unknown>
  ) => void;
}

export function sendTakes(sessionId: string, login: string | undefined): SendTakes {
  const storage = login === undefined ? undefined : pageStorage();
  const key = `${ENTRY_PREFIX}${login}:${sessionId}`;
  const positions = new Map<string, SendTake>();
  const kept = storage === undefined ? undefined : readEntry(storage, key);
  if (keptShape(kept) && kept.login === login && kept.sessionId === sessionId) {
    for (const { messageId, position } of kept.takes) positions.set(messageId, position);
  }
  return {
    positions,
    remember(observed, unread) {
      let changed = false;
      for (const messageId of unread.keys()) changed = positions.delete(messageId) || changed;
      for (const [messageId, { at, id }] of observed) {
        if (unread.has(messageId)) continue;
        const before = positions.get(messageId);
        if (before !== undefined && before.id === id && before.at === at) continue;
        positions.delete(messageId);
        positions.set(messageId, { at, id });
        changed = true;
      }
      for (const messageId of positions.keys()) {
        if (positions.size <= KEPT_TAKES) break;
        positions.delete(messageId);
      }
      if (!changed || storage === undefined) return;
      const takes = Array.from(positions, ([messageId, position]) => ({ messageId, position }));
      try {
        storage.setItem(key, JSON.stringify({ login, sessionId, takes, version: 2 }));
      } catch {}
    },
  };
}

export function resetSendTakes(): void {
  const storage = pageStorage();
  if (storage === undefined) return;
  for (const entry of entryNames(storage, ENTRY_PREFIX)) removeEntry(storage, entry);
}
