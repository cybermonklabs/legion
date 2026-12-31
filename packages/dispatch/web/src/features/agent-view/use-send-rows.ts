import type { AgentConversationMessage, MessageWithTrees } from "@legion/contracts";
import { type RefObject, useLayoutEffect, useMemo, useState, useSyncExternalStore } from "react";

import type { CreateAgentMessageInput } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { type HeldSend, stoppable, useSessionSendLandings } from "../conversation/held-sends";
import { agentMessage, isSessionSend } from "../conversation/send-request";
import { isViewer } from "../refs/actor";
import {
  compareMessages,
  type DispatchTurn,
  matchTurnBody,
  type StreamMessage,
  type StreamPosition,
} from "./conversation";
import { type KeyedMessage, messageKey } from "./dispatch-marks";

const RECENT_SENDS = 50;

interface SendAttempt {
  readonly rowKey: string;
  readonly requestKey: string;
  readonly attemptId: number;
  readonly delivery?: CreateAgentMessageInput["delivery"];
  readonly restored?: true;
}

type HeldSlot = SendAttempt & { readonly kind: "held"; readonly send: HeldSend };
type PostedSlot = SendAttempt & { readonly kind: "posted"; readonly message: MessageWithTrees };
type AcknowledgedSlot = SendAttempt & { readonly kind: "acknowledged"; readonly body: string };
type BoundSlot = SendAttempt & {
  readonly kind: "bound";
  readonly messageId: string;
  readonly held: boolean;
};

export type SendSlot = HeldSlot | PostedSlot | AcknowledgedSlot | BoundSlot;

interface Landing {
  readonly ordinal: number;
  readonly slot: PostedSlot | AcknowledgedSlot;
}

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
  readonly deferred: ReadonlyMap<string, DeferredTurn>;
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

export function sendSlotBody(slot: HeldSlot | AcknowledgedSlot): string {
  return slot.kind === "held" ? slot.send.draft.draft.body : slot.body;
}

function attemptOf({ id, request, restored, rowKey }: HeldSend): SendAttempt {
  const delivery = isSessionSend(request) ? agentMessage(request).delivery : undefined;
  return { attemptId: id, delivery, requestKey: request.sendKey, restored, rowKey };
}

export function useSendRows(
  previous: RefObject<SendRowsCommit | null>,
  pending: readonly HeldSend[],
  stored: readonly AgentConversationMessage[],
  turns: ReadonlyMap<string, DispatchTurn>,
  sessionId: string,
  viewer: string | undefined,
  refusedMessages: ReadonlySet<string> | undefined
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
      byKey.set(key, byKey.has(key) ? null : message.id);
    }
    return { byId, byKey };
  }, [stored, viewer]);
  const rows = useMemo(
    () => reconcile(previous.current?.rows ?? null, pending, recent, index, turns, refusedMessages),
    [index, pending, previous, recent, refusedMessages, turns]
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
  turns: ReadonlyMap<string, DispatchTurn>,
  refusedMessages: ReadonlySet<string> | undefined
): ReconciledRows {
  const slots = new Map<string, SendSlot>();
  const byMessage = new Map<string, BoundSlot | PostedSlot>();
  const posted: MessageWithTrees[] = [];
  const readLandings = new Set<string>();
  let firstInFlight: InFlightSlot | undefined;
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
    const { attemptId, delivery, requestKey, restored, rowKey } = slot;
    const before = previous?.slots.get(rowKey);
    const priorId = before?.requestKey === requestKey ? sendMessageId(before) : undefined;
    const messageId =
      slot.kind === "posted" ? slot.message.id : (priorId ?? stored.byKey.get(requestKey));
    if (messageId == null || byMessage.has(messageId) || !stored.byId.has(messageId)) {
      return undefined;
    }
    return {
      attemptId,
      delivery,
      held: slot.kind === "held",
      kind: "bound",
      messageId,
      requestKey,
      restored,
      rowKey,
    };
  }

  for (const slot of previous?.slots.values() ?? []) {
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
    if (slot.kind === "posted" && refusedMessages?.has(slot.message.id)) continue;
    if (slot.kind === "posted" && byMessage.has(slot.message.id)) {
      readLandings.add(slot.rowKey);
      continue;
    }
    const bound = binding(slot);
    if (bound !== undefined) readLandings.add(slot.rowKey);
    occupy(bound ?? slot);
  }

  const deferred = new Map<string, DeferredTurn>();
  const seen = new Set<string>();

  function deferTurn(streamedId: string, turn: DispatchTurn): DeferredTurn | undefined {
    const prior = previous?.deferred.get(streamedId)?.slot;
    if (prior === undefined && previous?.seen.has(streamedId)) return undefined;
    const holder = prior ?? firstInFlight;
    const slot = holder === undefined ? undefined : slots.get(holder.rowKey);
    const current = slot?.attemptId === holder?.attemptId ? slot : undefined;
    if (current !== undefined && holdsStreamTurns(current)) {
      const matchesBody = matchTurnBody(turn, sendSlotBody(current)) !== undefined;
      if ((current.kind === "held" && turn.via === "turn") || matchesBody) {
        return { matchesBody, slot: current };
      }
    }
    const acknowledged = awaitingRead.find(
      (candidate) => matchTurnBody(turn, candidate.body) !== undefined
    );
    return acknowledged === undefined ? undefined : { matchesBody: true, slot: acknowledged };
  }

  for (const [streamedId, turn] of turns) {
    if (stored.byId.has(turn.dispatchMessageId) || byMessage.has(turn.dispatchMessageId)) {
      seen.add(streamedId);
      continue;
    }
    const waiting = deferTurn(streamedId, turn);
    if (waiting === undefined) seen.add(streamedId);
    else deferred.set(streamedId, waiting);
  }
  return { byMessage, deferred, posted, readLandings, seen, slots, storedById: stored.byId };
}

type InFlightSlot = HeldSlot & {
  readonly send:
    | { readonly status: "sending" }
    | { readonly status: "late"; readonly stopping: false };
};

interface DeferredTurn {
  readonly matchesBody: boolean;
  readonly slot: InFlightSlot | AcknowledgedSlot;
}

function holdsStreamTurns(slot: SendSlot): slot is InFlightSlot | AcknowledgedSlot {
  if (slot.kind === "acknowledged") return true;
  if (slot.kind !== "held") return false;
  const send = slot.send;
  return send.status === "sending" || stoppable(send);
}

export function takesTurn(slot: SendSlot): boolean {
  if (slot.kind === "held" && slot.send.status === "refused") return false;
  return slot.delivery === "steer" || slot.delivery === "aside";
}

interface TranscriptTail {
  readonly id: string;
  readonly at: number;
}

export type TranscriptMessage = KeyedMessage & {
  readonly storedAt?: string;
  readonly stream?: StreamPosition;
};

export interface TranscriptSend {
  readonly bound?: true;
  readonly awaitsTurn?: true;
  readonly message: TranscriptMessage;
  readonly restored?: true;
  readonly storedAt?: string;
  readonly stream?: StreamPosition;
}

type SendPosition = TranscriptTail | null | { readonly seenStreamTail: StreamPosition | undefined };

interface PlacedTranscript {
  readonly awaiting: ReadonlySet<string>;
  readonly messages: readonly TranscriptMessage[];
  readonly positions: ReadonlyMap<string, SendPosition>;
  readonly ready: boolean;
  readonly streamTail: StreamPosition | undefined;
  readonly tail: TranscriptTail | null;
  readonly taken: ReadonlyMap<string, StreamPosition>;
}

const messageTime = (message: TranscriptMessage): number =>
  message.stream?.at ?? message.createdAt?.getTime() ?? 0;

function anchorOf(message: TranscriptMessage | undefined): TranscriptTail | null {
  return message === undefined ? null : { at: messageTime(message), id: messageKey(message) };
}

function isAfterSend(
  row: TranscriptMessage,
  send: TranscriptSend,
  position: SendPosition,
  replayedIds: ReadonlySet<string>,
  missingAnchors: ReadonlySet<string>
): boolean {
  if (row.storedAt !== undefined) {
    return send.storedAt !== undefined && compareTimestamps(row.storedAt, send.storedAt) > 0;
  }
  const stream = row.stream;
  if (stream !== undefined && send.stream !== undefined) {
    return compareMessages(stream, send.stream) > 0;
  }
  if (position === null) return true;
  if ("at" in position) {
    const at = messageTime(row);
    return at > position.at || (at === position.at && !missingAnchors.has(position.id));
  }
  if (stream === undefined) return false;
  const seen = position.seenStreamTail;
  return (
    !replayedIds.has(stream.id) &&
    (seen === undefined || (stream.id !== seen.id && compareMessages(stream, seen) > 0))
  );
}

function belowLostEcho(
  row: TranscriptMessage,
  group: number,
  sends: readonly { readonly send: TranscriptSend }[],
  awaited: ReadonlySet<string> | undefined
): number {
  const stream = row.stream;
  if (stream === undefined) return group;
  let below = group;
  let pastTake = false;
  for (let i = group; i < sends.length; i++) {
    const send = sends[i]?.send;
    const turn = send?.stream;
    if (send === undefined || turn === undefined || compareMessages(stream, turn) <= 0) continue;
    pastTake ||= awaited?.has(send.message.id) === true;
    if (pastTake) below = i + 1;
  }
  return below;
}

function withWaiting(
  messages: readonly TranscriptMessage[],
  waiting: readonly TranscriptSend[],
  pending: ReadonlySet<string>
): readonly TranscriptMessage[] {
  if (waiting.length === 0) return messages;
  const placed = [...messages];
  for (const send of waiting) {
    let at = 0;
    for (const [index, row] of placed.entries()) {
      if (
        !pending.has(row.id) &&
        (row.storedAt === undefined ||
          send.storedAt === undefined ||
          compareTimestamps(row.storedAt, send.storedAt) <= 0)
      ) {
        at = index + 1;
      }
    }
    placed.splice(at, 0, send.message);
  }
  return placed;
}

export function placeSendRows(
  previous: PlacedTranscript | null,
  candidates: readonly TranscriptMessage[],
  local: ReadonlyMap<string, TranscriptSend>,
  replayedIds: ReadonlySet<string>,
  initialReady: boolean
): PlacedTranscript {
  const ready = initialReady || previous?.ready === true;
  const taken = new Map<string, StreamPosition>();
  const fixed = new Map<string, TranscriptSend>();
  const ordered = [...candidates];
  const waiting: TranscriptSend[] = [];
  const awaiting = new Set<string>();
  for (const [id, send] of local) {
    const turn = send.stream ?? previous?.taken.get(id);
    if (turn !== undefined) taken.set(id, turn);
    if (send.bound !== true) {
      fixed.set(id, send.stream === turn ? send : { ...send, awaitsTurn: undefined, stream: turn });
    } else if (turn !== undefined) {
      const { storedAt: _storedAt, ...message } = send.message;
      ordered.push({ ...message, stream: turn });
    } else if (send.awaitsTurn) {
      awaiting.add(id);
      waiting.push(send);
    } else {
      ordered.push(send.message);
    }
  }
  const positions = new Map<string, SendPosition>();
  for (const [id, position] of previous?.positions ?? []) {
    if (fixed.has(id)) positions.set(id, position);
  }
  const survivingSends = positions.size;
  let firstNewPress = fixed.size;
  for (const [id, send] of fixed) {
    if (positions.has(id)) continue;
    if (!send.restored) firstNewPress = Math.min(firstNewPress, positions.size);
    positions.set(
      id,
      previous?.ready === true && !send.restored
        ? previous.tail
        : { seenStreamTail: send.restored ? undefined : previous?.streamTail }
    );
  }
  const anchorTimes = new Set<number>();
  const missingAnchors = new Set<string>();
  const sends = [];
  const pending = new Set<string>();
  for (const [id, position] of positions) {
    const send = fixed.get(id);
    if (send === undefined) continue;
    sends.push({ position, send });
    if (send.awaitsTurn) {
      awaiting.add(id);
      pending.add(id);
    }
    if (position !== null && "at" in position) {
      anchorTimes.add(position.at);
      missingAnchors.add(position.id);
    }
  }

  const drawn = new Map<string, { readonly group: number; readonly index: number }>();
  if (sends.length > 0 && previous !== null) {
    let group = 0;
    for (const [index, row] of previous.messages.entries()) {
      if (previous.positions.has(row.id)) {
        if (fixed.has(row.id)) {
          group++;
          continue;
        }
      } else if (previous.awaiting.has(row.id)) {
        continue;
      }
      const key = messageKey(row);
      const placement = { group, index };
      drawn.set(key, placement);
      if (key !== row.id) drawn.set(row.id, placement);
    }
  }
  function priorOf(row: KeyedMessage) {
    const key = messageKey(row);
    return drawn.get(key) ?? (key === row.id ? undefined : drawn.get(row.id));
  }

  const timeline = ordered.sort((left, right) => {
    const at = messageTime(left);
    const byTime = at - messageTime(right);
    if (byTime !== 0) return byTime;
    if (anchorTimes.has(at)) {
      const leftIndex = priorOf(left)?.index ?? Infinity;
      const rightIndex = priorOf(right)?.index ?? Infinity;
      if (leftIndex !== rightIndex) return leftIndex - rightIndex;
    }
    if (left.stream === undefined) return right.stream === undefined ? 0 : 1;
    if (right.stream === undefined) return -1;
    return compareMessages(left.stream, right.stream);
  });
  let streamTail: StreamPosition | undefined;
  for (const row of timeline) {
    if (missingAnchors.size > 0) missingAnchors.delete(messageKey(row));
    const stream = row.stream;
    if (
      stream !== undefined &&
      (streamTail === undefined || compareMessages(stream, streamTail) > 0)
    ) {
      streamTail = stream;
    }
  }
  if (sends.length === 0) {
    const tail = anchorOf(timeline.at(-1));
    const messages = withWaiting(timeline, waiting, pending);
    return { awaiting, messages, positions, ready, streamTail, tail, taken };
  }

  const groups: TranscriptMessage[][] = [];
  for (const row of timeline) {
    const prior = priorOf(row);
    let group = prior?.group ?? 0;
    let last = sends.length;
    if (prior !== undefined) last = group < survivingSends ? group : firstNewPress;
    let firstWaiting = last;
    if (row.storedAt === undefined) {
      for (let i = group; i < last; i++) {
        if (sends[i]?.send.awaitsTurn) {
          firstWaiting = i;
          break;
        }
      }
    }
    for (let i = last; i > group; i--) {
      const entry = sends[i - 1];
      if (entry === undefined) continue;
      const turn = entry.send.stream;
      if (
        i > firstWaiting
          ? row.stream !== undefined && turn !== undefined && compareMessages(row.stream, turn) > 0
          : isAfterSend(row, entry.send, entry.position, replayedIds, missingAnchors)
      ) {
        group = i;
        break;
      }
    }
    if (prior !== undefined) group = belowLostEcho(row, group, sends, previous?.awaiting);
    const rows = groups[group];
    if (rows === undefined) groups[group] = [row];
    else rows.push(row);
  }

  const messages: TranscriptMessage[] = [];
  let lastRow: TranscriptMessage | undefined;
  for (let i = 0; i <= sends.length; i++) {
    const rows = groups[i];
    if (rows !== undefined) {
      const inStreamOrder = rows
        .filter((row): row is StreamMessage => row.stream !== undefined)
        .sort((left, right) => compareMessages(left.stream, right.stream));
      let next = 0;
      for (const row of rows) messages.push(row.stream === undefined ? row : inStreamOrder[next++]);
      lastRow = messages.at(-1);
    }
    const entry = sends[i];
    if (entry !== undefined) messages.push(entry.send.message);
  }
  return {
    awaiting,
    messages: withWaiting(messages, waiting, pending),
    positions,
    ready,
    streamTail,
    tail: anchorOf(lastRow),
    taken,
  };
}
