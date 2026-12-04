import type { AgentConversationMessage, MessageWithTrees } from "@legion/contracts";
import { useLayoutEffect, useMemo, useRef, useState } from "react";

import { type HeldSend, useHeldSendOutcomes } from "../conversation/held-sends";
import { isViewer } from "../refs/actor";
import type { DispatchTurn } from "./conversation";

// Match the recent root window in listAgentMessages. Unread conversations in the GET are
// independent of this cap on local acknowledgements.
const RECENT_SENDS = 50;

type Landing = { readonly ordinal: number } & (
  | { readonly answer: MessageWithTrees }
  | { readonly answer: null; readonly body: string }
);

interface Landings {
  readonly count: number;
  readonly recent: ReadonlyMap<string, Landing>;
}

interface SendSlot {
  readonly id: string;
  readonly body?: string;
  readonly held?: HeldSend;
  readonly posted?: MessageWithTrees;
  readonly messageId?: string;
}

/** Local slots keep their press-time position and bind to a real message id, not to the text.
 *  A key from a different tab or an old API request has no slot in this view. */
export function useSendRows(
  pending: readonly HeldSend[],
  stored: readonly AgentConversationMessage[],
  turns: ReadonlyMap<string, DispatchTurn>,
  sessionId: string,
  viewer: string | undefined
) {
  const previous = useRef<ReconciledRows | null>(null);
  const [landings, setLandings] = useState<Landings>(() => ({ count: 0, recent: new Map() }));
  useHeldSendOutcomes((outcome) => {
    const { send: held } = outcome;
    const { edit, kind, owner, sendKey } = held.request;
    if (
      outcome.kind !== "landed" ||
      owner.kind !== "session" ||
      owner.sessionId !== sessionId ||
      edit !== undefined ||
      kind !== "comment"
    )
      return;
    // Only the direct-message POST answers this send; the store passes null when Dispatch
    // confirmed the write but could not replay its answer.
    const answer = (outcome.answer ?? null) as MessageWithTrees | null;
    const acknowledgement = answer === null ? { answer, body: held.draft.draft.body } : { answer };
    setLandings(({ count, recent }) => {
      const ordinal = count + 1;
      const next = new Map(recent);
      for (const [key, landing] of next) {
        if (ordinal - landing.ordinal < RECENT_SENDS) break;
        next.delete(key);
      }
      next.delete(sendKey);
      next.set(sendKey, { ...acknowledgement, ordinal });
      return { count: ordinal, recent: next };
    });
  });
  const storedById = useMemo(() => {
    const index = new Map<string, AgentConversationMessage>();
    for (const message of stored) index.set(message.id, message);
    return index;
  }, [stored]);
  let needsKey = pending.some(
    (send) =>
      send.status !== "refused" &&
      previous.current?.slots.get(send.request.sendKey)?.messageId === undefined
  );
  if (!needsKey) {
    for (const [key, { answer }] of landings.recent) {
      if (answer === null && previous.current?.slots.get(key)?.messageId === undefined) {
        needsKey = true;
        break;
      }
    }
  }
  const storedByKey = useMemo(() => {
    if (!needsKey) return undefined;
    const index = new Map<string, string | null>();
    for (const message of stored) {
      const key = message.send_request_key;
      if (key == null || !isViewer(message.author, viewer)) continue;
      // HTTP keys expire; even if a caller reuses one, two stored messages are two rows.
      index.set(key, index.has(key) ? null : message.id);
    }
    return index;
  }, [needsKey, stored, viewer]);
  const rows = useMemo(
    () => reconcile(previous.current, pending, landings.recent, storedById, storedByKey, turns),
    [landings.recent, pending, storedById, storedByKey, turns]
  );
  useLayoutEffect(() => {
    previous.current = rows;
    if (rows.readLandings.size !== 0) {
      setLandings(({ count, recent }) => {
        const next = new Map(recent);
        for (const key of rows.readLandings) {
          if (next.get(key) === landings.recent.get(key)) next.delete(key);
        }
        return { count, recent: next };
      });
    }
  }, [landings.recent, rows]);
  return { ...rows, storedById };
}

function reconcile(
  previous: ReconciledRows | null,
  pending: readonly HeldSend[],
  landings: ReadonlyMap<string, Landing>,
  stored: ReadonlyMap<string, AgentConversationMessage>,
  byKey: ReadonlyMap<string, string | null> | undefined,
  turns: ReadonlyMap<string, DispatchTurn>
): ReconciledRows {
  const slots = new Map<string, SendSlot>();
  const byMessage = new Map<string, SendSlot>();
  const posted: MessageWithTrees[] = [];
  const readLandings = new Set<string>();
  const unbound = new Set<string>();

  function place(key: string, held: HeldSend | undefined, landing: Landing | undefined): void {
    const before = previous?.slots.get(key);
    const matching =
      held?.status !== "refused" ? (before?.messageId ?? byKey?.get(key)) : undefined;
    const candidate = landing?.answer?.id ?? matching ?? undefined;
    const messageId = candidate !== undefined && !byMessage.has(candidate) ? candidate : undefined;
    const read = messageId !== undefined && stored.has(messageId);
    if (landing !== undefined && (read || (messageId === undefined && landing.answer !== null))) {
      readLandings.add(key);
    }
    if (messageId === undefined && landing?.answer != null) return;

    const slot: SendSlot = {
      body: landing?.answer === null && !read ? landing.body : undefined,
      held,
      id: `send:${key}`,
      messageId,
      posted: !read ? (landing?.answer ?? undefined) : undefined,
    };
    slots.set(key, slot);
    if (messageId !== undefined) {
      byMessage.set(messageId, slot);
      if (slot.posted !== undefined) posted.push(slot.posted);
    } else if (held?.status === "sending" || (held?.status === "late" && !held.stopping)) {
      unbound.add(key);
    }
  }

  for (const [key, slot] of previous?.slots ?? []) {
    // A landed alias lives as long as the stored row is in the transcript. A refused (or
    // discarded) write must not hide a record that Dispatch actually committed.
    const { messageId } = slot;
    if (
      slot.held !== undefined ||
      landings.has(key) ||
      messageId === undefined ||
      !stored.has(messageId)
    )
      continue;
    const alias =
      slot.body === undefined && slot.posted === undefined ? slot : { id: slot.id, messageId };
    slots.set(key, alias);
    byMessage.set(messageId, alias);
  }
  for (const send of pending) {
    const key = send.request.sendKey;
    if (!landings.has(key)) place(key, send, undefined);
  }
  for (const [key, landing] of landings) place(key, undefined, landing);

  const tagged = new Map<string, string | undefined>();
  const firstUnbound = unbound.values().next().value;
  for (const [streamedId, turn] of turns) {
    // The stream carries only the database id. Before GET or POST identifies the message,
    // defer a newly arrived, unknown tag during an in-flight Send. Never take away a turn
    // the reader already saw; a deferred tag is released with the Send it was waiting on.
    const waitFor = previous?.tagged.has(streamedId)
      ? previous.tagged.get(streamedId)
      : firstUnbound;
    if (
      waitFor !== undefined &&
      unbound.has(waitFor) &&
      !stored.has(turn.dispatchMessageId) &&
      !byMessage.has(turn.dispatchMessageId)
    ) {
      tagged.set(streamedId, waitFor);
    } else {
      tagged.set(streamedId, undefined);
    }
  }
  return { byMessage, posted, readLandings, slots, tagged };
}

interface ReconciledRows {
  readonly byMessage: ReadonlyMap<string, SendSlot>;
  readonly posted: readonly MessageWithTrees[];
  readonly readLandings: ReadonlySet<string>;
  readonly slots: ReadonlyMap<string, SendSlot>;
  readonly tagged: ReadonlyMap<string, string | undefined>;
}
