import { AGENT_STREAM_LIMITS } from "@legion/contracts/agent-stream";

import { entryNames, pageStorage, readEntry, removeEntry, shape } from "../writes/tab-storage";
import type { StreamPosition } from "./conversation";

/** The most takes one session's view keeps, as many as the replay holds messages
 *  (`AGENT_STREAM_LIMITS.historyMessages`) and more than the stored read's window of recent
 *  messages. The oldest take goes first. */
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

/** Where the session took a stored message: its row's `at` and id, as the session sent them. */
export type SendTake = Pick<StreamPosition, "at" | "id">;

export interface SendTakes {
  /** Where the session took each stored message, by its Dispatch id, as this tab saw it. */
  readonly positions: ReadonlyMap<string, SendTake>;
  /** Keeps each take a merge observed, for the merges after it and for a reload. */
  readonly remember: (observed: ReadonlyMap<string, SendTake>) => void;
}

/**
 * This tab's cache of where the session took each stored message of session `sessionId`: the
 * `at` and id of the session row whose words matched the stored message it named. The replay a
 * reload reads holds only the newest entries, so a take whose row left it would leave its stored
 * copy at the stored time; this keeps the take's `at`, so the reload draws the message there and
 * every later row below it. A view that never saw the take draws the message at its stored time
 * until native history brings the row back ("Load earlier turns"). Only the row's `at` and id are
 * kept: no words, no acceptance time and no press slot. It is kept as the page keeps its held
 * writes (`../writes/tab-storage.ts`), for one login.
 */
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
    remember(observed) {
      let changed = false;
      for (const [messageId, { at, id }] of observed) {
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
      } catch {
        // A tab whose storage refuses the entry keeps its takes for this page's life only.
      }
    },
  };
}

/** Removes every session's kept takes from the tab. The unit suite's preload calls it after each
 *  test, as it does for the page's other kept stores, so no test places a row by another's take. */
export function resetSendTakes(): void {
  const storage = pageStorage();
  if (storage === undefined) return;
  for (const entry of entryNames(storage, ENTRY_PREFIX)) removeEntry(storage, entry);
}
