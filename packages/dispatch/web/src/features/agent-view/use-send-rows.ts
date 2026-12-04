import type { AgentConversationMessage, MessageWithTrees } from "@legion/contracts";
import { type RefObject, useLayoutEffect, useMemo, useState, useSyncExternalStore } from "react";

import { compareTimestamps } from "../../lib/timestamps";
import { type HeldSend, stoppable, useSessionSendLandings } from "../conversation/held-sends";
import { isViewer } from "../refs/actor";
import { type DispatchTurn, matchTurnBody, type StreamPosition } from "./conversation";
import { type KeyedMessage, messageKey } from "./dispatch-marks";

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
  readonly held: boolean;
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
    if (holdsStreamTurns(slot)) {
      if (slot.kind === "acknowledged") awaitingRead.push(slot);
      else firstInFlight ??= slot;
    }
  }

  function binding(slot: HeldSlot | PostedSlot | AcknowledgedSlot): BoundSlot | undefined {
    const { attemptId, requestKey, restored, rowKey } = slot;
    const before = previous?.slots.get(rowKey);
    const priorId = before?.requestKey === requestKey ? sendMessageId(before) : undefined;
    const messageId =
      slot.kind === "posted" ? slot.message.id : (priorId ?? stored.byKey.get(requestKey));
    if (messageId == null || byMessage.has(messageId) || !stored.byId.has(messageId)) {
      return undefined;
    }
    return {
      attemptId,
      held: slot.kind === "held",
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
      !slot.held &&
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

  // A new tag can belong to the Send in flight, or to a no-answer Send whose text it
  // could reproduce. Only the later GET can bind the latter. Never carry a wait into Retry.
  function attemptForTurn(streamedId: string, turn: DispatchTurn): SendAttempt | undefined {
    const waiting = previous?.deferred.get(streamedId);
    if (waiting !== undefined) return waiting;
    if (previous?.seen.has(streamedId)) return undefined;
    if (firstInFlight !== undefined) return firstInFlight;
    return awaitingRead.find(({ body }) => matchTurnBody(turn, body) !== undefined);
  }

  for (const [streamedId, turn] of turns) {
    if (stored.byId.has(turn.dispatchMessageId) || byMessage.has(turn.dispatchMessageId)) {
      seen.add(streamedId);
      continue;
    }
    const waitFor = attemptForTurn(streamedId, turn);
    const current = waitFor === undefined ? undefined : slots.get(waitFor.rowKey);
    if (
      waitFor !== undefined &&
      current?.attemptId === waitFor.attemptId &&
      holdsStreamTurns(current)
    ) {
      deferred.set(streamedId, waitFor);
    } else {
      seen.add(streamedId);
    }
  }
  return { byMessage, deferred, posted, readLandings, seen, slots, storedById: stored.byId };
}

type InFlightSlot = HeldSlot & {
  readonly send:
    | { readonly status: "sending" }
    | { readonly status: "late"; readonly stopping: false };
};

function holdsStreamTurns(slot: SendSlot): slot is InFlightSlot | AcknowledgedSlot {
  if (slot.kind === "acknowledged") return true;
  if (slot.kind !== "held") return false;
  const send = slot.send;
  return send.status === "sending" || stoppable(send);
}

interface TranscriptTail {
  readonly id: string;
  readonly at: number;
}

/** A stored row keeps the precision that its render time (a Date) cannot hold. */
export type TranscriptMessage = KeyedMessage & {
  readonly storedAt?: string;
  readonly stream?: StreamPosition;
};

export interface TranscriptSend {
  readonly bound: boolean;
  readonly message: KeyedMessage;
  readonly restored?: true;
  readonly storedAt?: string;
  readonly stream?: StreamPosition;
}

// A null anchor pins the Send before every transcript row.
type SendPosition = TranscriptTail | null | { readonly seenStreamTail: StreamPosition | undefined };

interface PlacedTranscript {
  readonly indices: ReadonlyMap<string, number>;
  readonly messages: readonly KeyedMessage[];
  readonly positions: ReadonlyMap<string, SendPosition>;
  readonly ready: boolean;
  readonly streamTail: StreamPosition | undefined;
  readonly tail: TranscriptTail | null;
}

const messageTime = (message: KeyedMessage): number => message.createdAt?.getTime() ?? 0;

function compareStream(left: StreamPosition, right: StreamPosition): number {
  return left.at - right.at || left.sequence - right.sequence;
}

function anchorOf(message: KeyedMessage | undefined): TranscriptTail | null {
  return message === undefined ? null : { at: messageTime(message), id: messageKey(message) };
}

function firstAfterTime(timeline: readonly KeyedMessage[], at: number): number {
  let start = 0;
  let end = timeline.length;
  while (start < end) {
    const mid = Math.floor((start + end) / 2);
    const row = timeline[mid];
    if (row !== undefined && messageTime(row) <= at) start = mid + 1;
    else end = mid;
  }
  return start;
}

function anchoredIndex(
  timeline: readonly KeyedMessage[],
  indices: ReadonlyMap<string, number>,
  position: TranscriptTail | null
): number {
  if (position === null) return 0;
  const anchor = indices.get(position.id);
  // If replay dropped the predecessor, its timestamp still locates the slot.
  return anchor === undefined ? firstAfterTime(timeline, position.at) : anchor + 1;
}

function provisionalIndex(
  timeline: readonly TranscriptMessage[],
  send: TranscriptSend,
  seenStreamTail: StreamPosition | undefined,
  replayedIds: ReadonlySet<string>
): number {
  const firstStored =
    send.storedAt === undefined
      ? timeline.length
      : firstAfterTime(timeline, new Date(send.storedAt).getTime() - 1);
  for (const [index, row] of timeline.entries()) {
    if (index >= firstStored && row.storedAt !== undefined && send.storedAt !== undefined) {
      if (compareTimestamps(row.storedAt, send.storedAt) > 0) return index;
    } else if (row.stream !== undefined) {
      if (send.stream !== undefined) {
        if (compareStream(row.stream, send.stream) > 0) return index;
      } else if (
        !replayedIds.has(row.id) &&
        row.id !== seenStreamTail?.id &&
        (seenStreamTail === undefined || compareStream(row.stream, seenStreamTail) > 0)
      ) {
        return index;
      }
    }
  }
  return timeline.length;
}

/** A Send pressed with history ready stays after the last visible transcript row. Otherwise
 *  place it provisionally before the first later row: compare exact Dispatch times for stored
 *  rows, and the echo's host time and sequence for stream rows. Until an echo can place it,
 *  keep it ahead of new frames but after replayed and already visible stream history. Fix that
 *  position only after the stored read confirms the Send and the initial replay and matching
 *  echo have arrived, or after the stored read confirms it and Dispatch has refused the stream. */
export function placeSendRows(
  previous: PlacedTranscript | null,
  candidates: readonly TranscriptMessage[],
  local: ReadonlyMap<string, TranscriptSend>,
  replayedIds: ReadonlySet<string>,
  initialReady: boolean,
  streamUnavailable: boolean
): PlacedTranscript {
  const ready = initialReady || previous?.ready === true;
  const positions = new Map<string, SendPosition>();
  // Keep the first press order as the write store, POST and GET hand rows to one another.
  for (const [id, position] of previous?.positions ?? []) {
    if (local.has(id)) positions.set(id, position);
  }
  for (const [id, send] of local) {
    if (positions.has(id)) continue;
    positions.set(
      id,
      previous?.ready === true && !send.restored
        ? previous.tail
        : { seenStreamTail: send.restored ? undefined : previous?.streamTail }
    );
  }
  const anchorTimes = new Set<number>();
  for (const position of positions.values()) {
    if (position !== null && "at" in position) anchorTimes.add(position.at);
  }
  const timeline = [...candidates].sort((left, right) => {
    const at = messageTime(left);
    const byTime = at - messageTime(right);
    if (byTime !== 0) return byTime;
    if (previous !== null && anchorTimes.has(at)) {
      // New turns in an anchor's millisecond go after the turns that were already visible.
      const leftIndex = previous.indices.get(messageKey(left)) ?? Infinity;
      const rightIndex = previous.indices.get(messageKey(right)) ?? Infinity;
      if (leftIndex !== rightIndex) return leftIndex - rightIndex;
    }
    if (left.stream === undefined) return right.stream === undefined ? 0 : 1;
    return right.stream === undefined ? -1 : compareStream(left.stream, right.stream);
  });
  const tail = anchorOf(timeline.at(-1));
  const indices = new Map<string, number>();
  let streamTail: StreamPosition | undefined;
  for (const [index, message] of timeline.entries()) {
    indices.set(messageKey(message), index);
    const stream = message.stream;
    if (
      stream !== undefined &&
      (streamTail === undefined || compareStream(stream, streamTail) > 0)
    ) {
      streamTail = stream;
    }
  }
  if (local.size === 0) return { indices, messages: timeline, positions, ready, streamTail, tail };
  const inserts = new Map<number, KeyedMessage[]>();
  // A stored row with a known position can also set an upper bound on earlier floating Sends.
  // Walk backwards so POST or GET cannot make that row pass a Send that was already before it.
  let nextIndex = timeline.length;
  for (const [id, position] of [...positions].reverse()) {
    const send = local.get(id);
    if (send === undefined) continue;
    let index: number;
    if (position !== null && "seenStreamTail" in position) {
      const provisional = provisionalIndex(timeline, send, position.seenStreamTail, replayedIds);
      index = Math.min(provisional, nextIndex);
      if (
        index === provisional &&
        ready &&
        send.bound &&
        (send.stream !== undefined || streamUnavailable)
      ) {
        positions.set(id, anchorOf(timeline[index - 1]));
      }
    } else {
      index = anchoredIndex(timeline, indices, position);
    }
    nextIndex = index;
    const here = inserts.get(index);
    if (here === undefined) inserts.set(index, [send.message]);
    else here.unshift(send.message);
  }

  const messages: KeyedMessage[] = [];
  for (const [index, message] of timeline.entries()) {
    const here = inserts.get(index);
    if (here !== undefined) messages.push(...here);
    messages.push(message);
  }
  const end = inserts.get(timeline.length);
  if (end !== undefined) messages.push(...end);
  return { indices, messages, positions, ready, streamTail, tail };
}
