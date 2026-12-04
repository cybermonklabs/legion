import type { AgentConversationMessage, MessageWithTrees } from "@legion/contracts";
import { isShellCommandReport } from "@legion/contracts/agent-stream";
import { type RefObject, useLayoutEffect, useMemo, useState, useSyncExternalStore } from "react";

import { type HeldSend, useSessionSendLandings } from "../conversation/held-sends";
import { isViewer } from "../refs/actor";
import { type DispatchTurn, turnSaysBody } from "./conversation";
import { type KeyedMessage, turnKey } from "./dispatch-marks";

// Match the recent root window in listAgentMessages. Unread conversations in the GET are
// independent of this cap on local acknowledgements.
const RECENT_SENDS = 50;

interface SendAttempt {
  readonly rowKey: string;
  readonly requestKey: string;
  readonly attemptId: number;
  readonly restored?: true;
}

type HeldSlot = SendAttempt & { readonly kind: "held"; readonly send: HeldSend };
type PostedSlot = SendAttempt & { readonly kind: "posted"; readonly message: MessageWithTrees };
type AcknowledgedSlot = SendAttempt & { readonly kind: "acknowledged"; readonly body: string };
type BoundSlot = SendAttempt & {
  readonly kind: "bound";
  readonly messageId: string;
  // GET can confirm the identity while the POST is still out and the reader still has controls.
  readonly held: HeldSend | null;
};

export type SendSlot = HeldSlot | PostedSlot | AcknowledgedSlot | BoundSlot;

interface Landing {
  readonly ordinal: number;
  readonly slot: PostedSlot | AcknowledgedSlot;
}

/** Both snapshots (held writes and local answers) update in the same write-store turn. Read them
 *  on the same React lane so removing the hold cannot briefly expose the deferred stream turn. */
function landingStore() {
  let count = 0;
  let recent: ReadonlyMap<string, Landing> = new Map();
  let notify: (() => void) | undefined;
  return {
    snapshot: () => recent,
    subscribe: (listener: () => void) => {
      notify = listener;
      return () => {
        notify = undefined;
      };
    },
    record(send: HeldSend, answer: MessageWithTrees | null) {
      const attempt = attemptOf(send);
      const slot: Landing["slot"] =
        answer === null
          ? { ...attempt, body: send.draft.draft.body, kind: "acknowledged" }
          : { ...attempt, kind: "posted", message: answer };
      const ordinal = ++count;
      const next = new Map(recent);
      for (const [key, landing] of next) {
        if (ordinal - landing.ordinal < RECENT_SENDS) break;
        next.delete(key);
      }
      next.delete(slot.rowKey);
      next.set(slot.rowKey, { ordinal, slot });
      recent = next;
      notify?.();
    },
    forget(read: ReadonlySet<string>, rendered: ReadonlyMap<string, Landing>) {
      let next: Map<string, Landing> | undefined;
      for (const key of read) {
        const landing = rendered.get(key);
        if (landing === undefined || recent.get(key) !== landing) continue;
        next ??= new Map(recent);
        next.delete(key);
      }
      if (next !== undefined) {
        recent = next;
        notify?.();
      }
    },
  };
}

interface StoredIndex {
  readonly byId: ReadonlyMap<string, AgentConversationMessage>;
  readonly byKey: ReadonlyMap<string, string | null>;
}

export interface ReconciledRows {
  readonly byMessage: ReadonlyMap<string, BoundSlot | PostedSlot>;
  readonly posted: readonly MessageWithTrees[];
  readonly readLandings: ReadonlySet<string>;
  readonly slots: ReadonlyMap<string, SendSlot>;
  readonly deferred: ReadonlyMap<string, SendAttempt>;
  readonly seen: ReadonlySet<string>;
  readonly storedById: ReadonlyMap<string, AgentConversationMessage>;
}

export interface SendRowsCommit {
  readonly rows: ReconciledRows;
  readonly transcript: PlacedTranscript;
}

export function sendMessageId(slot: SendSlot): string | undefined {
  if (slot.kind === "bound") return slot.messageId;
  if (slot.kind === "posted") return slot.message.id;
  return undefined;
}

function attemptOf({ id, request, restored, rowKey }: HeldSend): SendAttempt {
  return { attemptId: id, requestKey: request.sendKey, restored, rowKey };
}

/** Local slots keep their first press's position and key even when Retry changes the HTTP
 * key. Only the current request can bind a slot to a stored message, never equal text. */
export function useSendRows(
  previous: RefObject<SendRowsCommit | null>,
  pending: readonly HeldSend[],
  stored: readonly AgentConversationMessage[],
  turns: ReadonlyMap<string, DispatchTurn>,
  sessionId: string,
  viewer: string | undefined
) {
  const [landings] = useState(landingStore);
  useSessionSendLandings(sessionId, landings.record);
  const recent = useSyncExternalStore(landings.subscribe, landings.snapshot);
  const index = useMemo((): StoredIndex => {
    const byId = new Map<string, AgentConversationMessage>();
    const byKey = new Map<string, string | null>();
    for (const message of stored) {
      byId.set(message.id, message);
      const key = message.send_request_key;
      if (key == null || !isViewer(message.author, viewer)) continue;
      // HTTP keys expire; even if a caller reused one, two stored messages are two rows.
      byKey.set(key, byKey.has(key) ? null : message.id);
    }
    return { byId, byKey };
  }, [stored, viewer]);
  const rows = useMemo(
    () => reconcile(previous.current?.rows ?? null, pending, recent, index, turns),
    [index, pending, previous, recent, turns]
  );
  useLayoutEffect(() => {
    landings.forget(rows.readLandings, recent);
  }, [landings, recent, rows]);
  return rows;
}

function reconcile(
  previous: ReconciledRows | null,
  pending: readonly HeldSend[],
  landings: ReadonlyMap<string, Landing>,
  stored: StoredIndex,
  turns: ReadonlyMap<string, DispatchTurn>
): ReconciledRows {
  const slots = new Map<string, SendSlot>();
  const byMessage = new Map<string, BoundSlot | PostedSlot>();
  const posted: MessageWithTrees[] = [];
  const readLandings = new Set<string>();
  let firstInFlight: HeldSlot | undefined;
  const awaitingRead: AcknowledgedSlot[] = [];

  function occupy(slot: SendSlot): void {
    slots.set(slot.rowKey, slot);
    if (slot.kind === "bound") byMessage.set(slot.messageId, slot);
    if (slot.kind === "posted") {
      byMessage.set(slot.message.id, slot);
      posted.push(slot.message);
    }
    if (firstInFlight === undefined && slot.kind === "held" && inFlight(slot.send)) {
      firstInFlight = slot;
    }
    if (slot.kind === "acknowledged") awaitingRead.push(slot);
  }

  function binding(slot: HeldSlot | PostedSlot | AcknowledgedSlot): BoundSlot | undefined {
    const { attemptId, requestKey, restored, rowKey } = slot;
    const before = previous?.slots.get(rowKey);
    const messageId =
      slot.kind === "posted"
        ? slot.message.id
        : ((before?.requestKey === requestKey ? sendMessageId(before) : undefined) ??
          stored.byKey.get(requestKey));
    if (messageId == null || byMessage.has(messageId) || !stored.byId.has(messageId)) {
      return undefined;
    }
    return {
      attemptId,
      held: slot.kind === "held" ? slot.send : null,
      kind: "bound",
      messageId,
      requestKey,
      restored,
      rowKey,
    };
  }

  for (const slot of previous?.slots.values() ?? []) {
    // Once the read has taken over, keep that row's local key as long as it is in the transcript.
    if (
      slot.kind === "bound" &&
      slot.held === null &&
      !landings.has(slot.rowKey) &&
      stored.byId.has(slot.messageId)
    ) {
      occupy(slot);
    }
  }
  for (const send of pending) {
    if (landings.has(send.rowKey)) continue;
    const held: HeldSlot = { ...attemptOf(send), kind: "held", send };
    occupy(send.status === "refused" ? held : (binding(held) ?? held));
  }
  for (const { slot } of landings.values()) {
    if (slot.kind === "posted" && byMessage.has(slot.message.id)) {
      readLandings.add(slot.rowKey);
      continue;
    }
    const bound = binding(slot);
    if (bound !== undefined) readLandings.add(slot.rowKey);
    occupy(bound ?? slot);
  }

  const deferred = new Map<string, SendAttempt>();
  const seen = new Set<string>();
  for (const [streamedId, turn] of turns) {
    if (stored.byId.has(turn.dispatchMessageId) || byMessage.has(turn.dispatchMessageId)) {
      seen.add(streamedId);
      continue;
    }
    // A new tag can belong to the Send in flight, or to a no-answer Send whose text it
    // could reproduce. Only the later GET can bind the latter. Never carry a wait into Retry.
    const waitFor =
      previous?.deferred.get(streamedId) ??
      (previous?.seen.has(streamedId)
        ? undefined
        : (firstInFlight ??
          awaitingRead.find(
            ({ body }) => isShellCommandReport(turn.text, body) || turnSaysBody(turn, body)
          )));
    const current = waitFor === undefined ? undefined : slots.get(waitFor.rowKey);
    if (
      waitFor !== undefined &&
      current?.attemptId === waitFor.attemptId &&
      (current.kind === "acknowledged" || (current.kind === "held" && inFlight(current.send)))
    ) {
      deferred.set(streamedId, waitFor);
    } else {
      seen.add(streamedId);
    }
  }
  return { byMessage, deferred, posted, readLandings, seen, slots, storedById: stored.byId };
}

function inFlight(send: HeldSend): boolean {
  return send.status === "sending" || (send.status === "late" && !send.stopping);
}

interface TranscriptTail {
  readonly id: string;
  readonly at: number;
}

// A pinned empty transcript has no predecessor. A floating Send has not chosen one yet.
type SendPosition = TranscriptTail | null | "floating";

interface PlacedTranscript {
  readonly indices: ReadonlyMap<string, number>;
  readonly messages: readonly KeyedMessage[];
  readonly positions: ReadonlyMap<string, SendPosition>;
  readonly tail: TranscriptTail | null;
}

const messageTime = (message: KeyedMessage): number => message.createdAt?.getTime() ?? 0;
export const messageKey = ({ id, metadata }: KeyedMessage): string =>
  metadata?.custom === undefined ? id : turnKey(metadata.custom, id);

function insertionIndex(
  timeline: readonly KeyedMessage[],
  indices: ReadonlyMap<string, number>,
  position: SendPosition
): number {
  if (position === "floating") return timeline.length;
  if (position === null) return 0;
  const anchor = indices.get(position.id);
  if (anchor !== undefined) return anchor + 1;
  // If replay dropped the predecessor, its timestamp still locates the slot.
  let start = 0;
  let end = timeline.length;
  while (start < end) {
    const mid = Math.floor((start + end) / 2);
    const row = timeline[mid];
    if (row !== undefined && messageTime(row) <= position.at) start = mid + 1;
    else end = mid;
  }
  return start;
}

/** A Send already held when the view opens, or restored by the shell after it opens, floats
 *  at the tail until both initial inputs arrive. A new press keeps the predecessor the reader
 *  could see at the press, even within the same millisecond. */
export function placeSendRows(
  previous: PlacedTranscript | null,
  candidates: readonly KeyedMessage[],
  local: readonly KeyedMessage[],
  restored: ReadonlySet<string>,
  initialReady: boolean
): PlacedTranscript {
  const pressTail = previous?.tail ?? null;
  const anchorTimes = new Set<number>();
  if (previous !== null) {
    for (const message of local) {
      const position = previous.positions.get(message.id);
      const anchor = position === undefined && !restored.has(message.id) ? pressTail : position;
      if (anchor != null && anchor !== "floating") anchorTimes.add(anchor.at);
    }
  }
  const timeline = [...candidates].sort((left, right) => {
    const at = messageTime(left);
    const byTime = at - messageTime(right);
    if (byTime !== 0 || previous === null || !anchorTimes.has(at)) return byTime;
    // New turns in an anchor's millisecond go after the turns that were already visible.
    const leftIndex = previous.indices.get(messageKey(left)) ?? Infinity;
    const rightIndex = previous.indices.get(messageKey(right)) ?? Infinity;
    return leftIndex === rightIndex ? 0 : leftIndex - rightIndex;
  });
  const last = timeline.at(-1);
  const tail = last === undefined ? null : { at: messageTime(last), id: messageKey(last) };
  const indices = new Map<string, number>();
  for (const [index, message] of timeline.entries()) indices.set(messageKey(message), index);
  const positions = new Map<string, SendPosition>();
  if (local.length === 0) return { indices, messages: timeline, positions, tail };

  const remaining = new Map<string, KeyedMessage>();
  for (const message of local) remaining.set(message.id, message);
  const inserts = new Map<number, KeyedMessage[]>();
  function insert(message: KeyedMessage, position: SendPosition): void {
    positions.set(message.id, position);
    const index = insertionIndex(timeline, indices, position);
    const here = inserts.get(index);
    if (here === undefined) inserts.set(index, [message]);
    else here.push(message);
  }
  // Preserve the earlier order when a row switches from the write store to the POST or GET.
  for (const [id, position] of previous?.positions ?? []) {
    const message = remaining.get(id);
    if (message === undefined) continue;
    insert(message, position === "floating" && initialReady ? tail : position);
    remaining.delete(id);
  }
  for (const message of remaining.values()) {
    const existedBeforeOpening = previous === null || restored.has(message.id);
    insert(message, existedBeforeOpening ? (initialReady ? tail : "floating") : pressTail);
  }

  const messages: KeyedMessage[] = [];
  for (const [index, message] of timeline.entries()) {
    const here = inserts.get(index);
    if (here !== undefined) messages.push(...here);
    messages.push(message);
  }
  const end = inserts.get(timeline.length);
  if (end !== undefined) messages.push(...end);
  return { indices, messages, positions, tail };
}
