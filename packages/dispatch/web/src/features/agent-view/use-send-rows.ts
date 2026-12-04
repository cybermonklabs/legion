import type { AgentConversationMessage, MessageWithTrees } from "@legion/contracts";
import { useLayoutEffect, useMemo, useRef, useState } from "react";

import { type HeldSend, useHeldSendOutcomes } from "../conversation/held-sends";
import { isViewer } from "../refs/actor";
import type { DispatchTurn } from "./conversation";
import type { KeyedMessage } from "./dispatch-marks";

interface Landing {
  readonly held: HeldSend;
  readonly answer: MessageWithTrees | null;
}

interface SendSlot {
  readonly id: string;
  readonly createdAt: Date;
  readonly held?: HeldSend;
  readonly body: string;
  readonly messageId?: string;
}

/** Local slots keep their press-time position and bind to a real message id, not to the text.
 *  A key from a different tab or an old API request has no slot in this view. */
export function useSendRows(
  pending: readonly HeldSend[],
  stored: readonly AgentConversationMessage[],
  streamed: readonly KeyedMessage[],
  turns: ReadonlyMap<string, DispatchTurn>,
  sessionId: string,
  viewer: string | undefined
): ReconciledRows {
  const previous = useRef<ReconciledRows | null>(null);
  const [landings, setLandings] = useState<ReadonlyMap<string, Landing>>(() => new Map());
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
    setLandings((before) => new Map(before).set(sendKey, { answer, held }));
  });
  const rows = useMemo(
    () => reconcile(previous.current, pending, landings, stored, streamed, turns, viewer),
    [landings, pending, stored, streamed, turns, viewer]
  );
  useLayoutEffect(() => {
    previous.current = rows;
    if (rows.readLandings.size !== 0) {
      setLandings((before) => {
        const next = new Map(before);
        for (const key of rows.readLandings) next.delete(key);
        return next;
      });
    }
  }, [rows]);
  return rows;
}

function reconcile(
  previous: ReconciledRows | null,
  pending: readonly HeldSend[],
  landings: ReadonlyMap<string, Landing>,
  stored: readonly AgentConversationMessage[],
  streamed: readonly KeyedMessage[],
  turns: ReadonlyMap<string, DispatchTurn>,
  viewer: string | undefined
): ReconciledRows {
  const storedIds = new Set(stored.map((message) => message.id));
  const byKey = new Map<string, string | null>();
  if (pending.length !== 0 || landings.size !== 0) {
    for (const message of stored) {
      const key = message.send_request_key;
      if (key == null || !isViewer(message.author, viewer)) continue;
      // HTTP keys expire; even if a caller reuses one, two stored messages are two rows.
      byKey.set(key, byKey.has(key) ? null : message.id);
    }
  }

  const slots = new Map<string, SendSlot>();
  const byMessage = new Map<string, SendSlot>();
  const posted: MessageWithTrees[] = [];
  const readLandings = new Set<string>();
  const unbound = new Set<string>();
  let tail: number | undefined;

  function afterTail(pressedAt: number): Date {
    if (tail === undefined) {
      tail = 0;
      for (const message of stored) tail = Math.max(tail, Date.parse(message.created_at));
      for (const message of streamed) tail = Math.max(tail, message.createdAt?.getTime() ?? 0);
      for (const slot of slots.values()) tail = Math.max(tail, slot.createdAt.getTime());
    }
    tail = Math.max(tail + 1, pressedAt);
    return new Date(tail);
  }

  function place(key: string, send: HeldSend, landing: Landing | undefined): void {
    const before = previous?.slots.get(key);
    const held = landing === undefined ? send : undefined;
    const matching = held?.status !== "refused" ? (before?.messageId ?? byKey.get(key)) : undefined;
    const candidate = landing?.answer?.id ?? matching ?? undefined;
    const messageId = candidate !== undefined && !byMessage.has(candidate) ? candidate : undefined;
    const createdAt = before?.createdAt ?? afterTail(send.pressedAt);
    if (tail !== undefined) tail = Math.max(tail, createdAt.getTime());
    const slot: SendSlot = {
      body: send.draft.draft.body,
      createdAt,
      held,
      id: `send:${key}`,
      messageId,
    };
    slots.set(key, slot);
    if (messageId !== undefined) {
      byMessage.set(messageId, slot);
      if (landing !== undefined) {
        if (storedIds.has(messageId)) readLandings.add(key);
        else if (landing.answer !== null) posted.push(landing.answer);
      }
    } else if (
      landing === undefined &&
      (send.status === "sending" || (send.status === "late" && !send.stopping))
    ) {
      unbound.add(key);
    } else if (landing?.answer != null) {
      readLandings.add(key);
      slots.delete(key);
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
      !storedIds.has(messageId)
    )
      continue;
    slots.set(key, slot);
    byMessage.set(messageId, slot);
  }
  for (const send of pending) {
    const key = send.request.sendKey;
    if (!landings.has(key)) place(key, send, undefined);
  }
  for (const [key, landing] of landings) place(key, landing.held, landing);

  const buffered = new Set<string>();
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
      !storedIds.has(turn.dispatchMessageId) &&
      !byMessage.has(turn.dispatchMessageId)
    ) {
      tagged.set(streamedId, waitFor);
      buffered.add(streamedId);
    } else {
      tagged.set(streamedId, undefined);
    }
  }
  return { buffered, byMessage, posted, readLandings, slots, tagged };
}

interface ReconciledRows {
  readonly buffered: ReadonlySet<string>;
  readonly byMessage: ReadonlyMap<string, SendSlot>;
  readonly posted: readonly MessageWithTrees[];
  readonly readLandings: ReadonlySet<string>;
  readonly slots: ReadonlyMap<string, SendSlot>;
  readonly tagged: ReadonlyMap<string, string | undefined>;
}
