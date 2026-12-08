import { expect, test } from "bun:test";
import type { MessageDeliveryMode } from "@legion/contracts";

import { permutations } from "../../__tests__/permutations";
import { sendRowId } from "../../lib/dispatch-turn-id";
import type { HeldSend } from "../conversation/held-sends";
import type { StreamMessage, StreamPosition } from "./conversation";
import { dispatchMetadata, type KeyedMessage, messageKey } from "./dispatch-marks";
import {
  placeSendRows,
  type SendSlot,
  type TranscriptMessage,
  type TranscriptSend,
  takesTurn,
} from "./use-send-rows";

const start = Date.parse("2026-09-27T21:17:00Z");

function streamed(
  id: string,
  ms: number,
  sequence: number,
  role: "assistant" | "user" = "user"
): TranscriptMessage {
  const at = start + ms;
  return { content: id, createdAt: new Date(at), id, role, stream: { at, id, sequence } };
}

function ordered(id: string, ms: number, sequence: number, order: number): TranscriptMessage {
  const at = start + ms;
  return {
    content: id,
    createdAt: new Date(at),
    id,
    role: "user",
    stream: { at, id, order, sequence },
  };
}

test.each([
  ["echo in the reconnect replay", 588],
  ["echo before the reconnect replay", 2_400],
] as const)("a Send waiting for its turn stays the last row with %s", (echoArrival, orderCount) => {
  const events = [
    "stored read",
    "initial replay",
    "press",
    "POST",
    "echo",
    "answer",
    "MID",
    "reconnect replay",
  ] as const;
  type Event = (typeof events)[number];
  const echoInReplay = echoArrival === "echo in the reconnect replay";
  const steps: readonly Event[] = echoInReplay ? events.filter((step) => step !== "echo") : events;
  const beforePress = streamed("before press", 10, 1);
  const lateStored: TranscriptMessage = {
    content: "older stored row",
    createdAt: new Date(start + 15),
    id: "dispatch:stored-older",
    role: "user",
    storedAt: "2026-09-27T21:17:00.015Z",
  };
  const storedEcho = {
    ...streamed("streamed copy of the older stored row", 15, 2),
    metadata: dispatchMetadata({ turn: lateStored.id }),
  };
  const lateReplay = streamed("older row from replay", 20, 3);
  const pressed: KeyedMessage = { content: "Send", id: sendRowId("press"), role: "user" };
  const storedAt = "2026-09-27T21:17:00.030001Z";
  const reconnected = streamed("older row from reconnect", 25, 4);
  const middle = streamed("MID", 40, 5);
  const echo = { at: start + 50, id: "echo of the Send", sequence: 6 };
  const answer = streamed("answer to the Send", 50, 7, "assistant");

  let orders = 0;
  for (const order of permutations(steps)) {
    const pressStep = order.indexOf("press");
    const reconnectStep = order.indexOf("reconnect replay");
    const echoStep = echoInReplay ? reconnectStep : order.indexOf("echo");
    // The reconnect follows the first replay and supplies the older row with or after the echo.
    // MID was emitted after the press but before its echo; either can reach the view first.
    if (
      reconnectStep < order.indexOf("initial replay") ||
      reconnectStep < echoStep ||
      echoStep < pressStep ||
      order.indexOf("POST") < pressStep ||
      order.indexOf("answer") < pressStep ||
      order.indexOf("MID") < pressStep
    ) {
      continue;
    }
    // A read that finished before the press cannot already contain the Send.
    const readIncludesSend = order.indexOf("stored read") > pressStep;
    orders++;
    const arrived = new Set<Event>();
    const replayedIds = new Set<string>();
    let previous = placeSendRows(null, [beforePress], new Map(), replayedIds, false);
    let previousSides = new Map<string, boolean>();
    for (const [step, event] of order.entries()) {
      arrived.add(event);
      if (event === "initial replay" || event === "reconnect replay") {
        for (const row of [beforePress, lateReplay, storedEcho]) replayedIds.add(row.id);
        if (arrived.has("MID")) replayedIds.add(middle.id);
        if (arrived.has("answer")) replayedIds.add(answer.id);
        if (event === "reconnect replay") replayedIds.add(reconnected.id);
      }

      const read = arrived.has("stored read");
      const replay = arrived.has("initial replay");
      const knownTime = (read && readIncludesSend) || arrived.has("POST") ? storedAt : undefined;
      const stream = step >= echoStep ? echo : undefined;
      const candidates = [beforePress];
      if (read) candidates.push(replay ? storedEcho : lateStored);
      if (replay) candidates.push(lateReplay);
      if (arrived.has("reconnect replay")) candidates.push(reconnected);
      if (arrived.has("MID")) candidates.push(middle);
      if (arrived.has("answer")) candidates.push(answer);
      const local = new Map<string, TranscriptSend>();
      if (arrived.has("press")) {
        const message =
          knownTime === undefined ? pressed : { ...pressed, createdAt: new Date(knownTime) };
        local.set(pressed.id, {
          awaitsTurn: stream === undefined ? true : undefined,
          message,
          storedAt: knownTime,
          stream,
        });
      }
      previous = placeSendRows(previous, candidates, local, replayedIds, read && replay);

      const context = `${order.join(" → ")}; after ${event}`;
      expect(
        previous.messages.filter(({ id }) => id === pressed.id),
        context
      ).toHaveLength(local.size);
      const keys = previous.messages.map(messageKey);
      expect(keys, context).toHaveLength(candidates.length + local.size);
      const sendIndex = keys.indexOf(pressed.id);
      const sides = new Map(keys.map((key, index) => [key, index < sendIndex]));
      sides.delete(pressed.id);
      expect(sides.size, context).toBe(candidates.length);
      for (const candidate of candidates) {
        expect(sides.has(messageKey(candidate)), context).toBe(true);
      }
      if (local.size === 0) continue;
      for (const [key, above] of previousSides) {
        // `answerAbove` below gives the answer's side at every step.
        if (key !== answer.id && sides.has(key)) {
          expect(sides.get(key), `${context}: ${key}`).toBe(above);
        }
      }
      expect(sides.get(beforePress.id), context).toBe(true);
      if (read) expect(sides.get(lateStored.id), context).toBe(true);
      if (replay) expect(sides.get(lateReplay.id), context).toBe(true);
      if (arrived.has("reconnect replay")) expect(sides.get(reconnected.id), context).toBe(true);
      if (arrived.has("MID")) expect(sides.get(middle.id), context).toBe(true);
      // Every row that arrives before the echo is drawn above the waiting Send. Lost echo
      // (`belowLostEcho`): an answer that arrived before the echo moves below the Send at the echo.
      const answerAbove = step < echoStep;
      if (arrived.has("answer")) expect(sides.get(answer.id), context).toBe(answerAbove);
      previousSides = sides;
    }
  }
  expect(orders).toBe(orderCount);
});

test("an empty ready press uses its echo before falling back to the empty anchor", () => {
  const message: KeyedMessage = { content: "Send", id: sendRowId("press"), role: "user" };
  const older = streamed("older row from reconnect", 25, 1);
  const echo = { at: start + 50, id: "echo of the Send", sequence: 2 };
  const replayedIds = new Set([older.id]);
  const local = new Map([[message.id, { message }]]);
  const ready = placeSendRows(null, [], new Map(), new Set(), true);
  const pressed = placeSendRows(ready, [], local, new Set(), true);

  const withoutEcho = placeSendRows(pressed, [older], local, replayedIds, true);
  expect(withoutEcho.messages.map(messageKey)).toEqual([message.id, older.id]);
  const withEcho = placeSendRows(
    pressed,
    [older],
    new Map([[message.id, { message, stream: echo }]]),
    replayedIds,
    true
  );
  expect(withEcho.messages.map(messageKey)).toEqual([older.id, message.id]);
});

/** A ready view with one older row and a Send pressed after it, waiting for its turn. */
function waitingSend() {
  const history = streamed("history", 10, 1);
  const message: KeyedMessage = { content: "Send", id: sendRowId("press"), role: "user" };
  const waiting = new Map<string, TranscriptSend>([[message.id, { awaitsTurn: true, message }]]);
  // Oh My Pi writes its context row (`envoy-answers-sent`) before the person's turn.
  const turn = { at: start + 583, id: "the Send's turn", sequence: 3 };
  const taken = new Map<string, TranscriptSend>([[message.id, { message, stream: turn }]]);
  const ready = placeSendRows(null, [history], new Map(), new Set(), true);
  const pressed = placeSendRows(ready, [history], waiting, new Set(), true);
  expect(pressed.messages.map(messageKey)).toEqual([history.id, message.id]);
  return { history, message, pressed, taken, waiting };
}

test("a row that arrives before the Send's turn is drawn above the waiting Send and stays there", () => {
  const { history, message, pressed, taken, waiting } = waitingSend();
  const context = streamed("envoy-answers-sent", 560, 2);

  const arrived = placeSendRows(pressed, [history, context], waiting, new Set(), true);
  expect(arrived.messages.map(messageKey)).toEqual([history.id, context.id, message.id]);
  const settled = placeSendRows(arrived, [history, context], taken, new Set(), true);
  expect(settled.messages.map(messageKey)).toEqual([history.id, context.id, message.id]);
});

test("a row that arrives after the Send's turn goes below the Send", () => {
  const { history, message, pressed, taken } = waitingSend();
  const answer = streamed("answer to the Send", 600, 4, "assistant");

  const settled = placeSendRows(pressed, [history], taken, new Set(), true);
  expect(settled.messages.map(messageKey)).toEqual([history.id, message.id]);
  const answered = placeSendRows(settled, [history, answer], taken, new Set(), true);
  expect(answered.messages.map(messageKey)).toEqual([history.id, message.id, answer.id]);
});

/** A ready view with one older row and a Send the session took and answered. */
function answeredSend() {
  const old = streamed("old", 10, 1);
  const message: KeyedMessage = { content: "Send", id: sendRowId("m"), role: "user" };
  // `sendRow` reads a Send's turn from the live conversation, so a Send whose turn frame left it
  // reads as waiting again.
  const waiting = new Map<string, TranscriptSend>([[message.id, { awaitsTurn: true, message }]]);
  const turn = { at: start + 20, id: "the Send's turn", sequence: 2 };
  const taken = new Map<string, TranscriptSend>([[message.id, { message, stream: turn }]]);
  const reply = streamed("reply", 30, 3, "assistant");
  const later = streamed("later", 40, 4);
  const next = streamed("next", 50, 5);
  const ready = placeSendRows(null, [old], new Map(), new Set(), true);
  const pressed = placeSendRows(ready, [old], waiting, new Set(), true);
  expect(pressed.messages.map(messageKey)).toEqual([old.id, message.id]);
  const answered = placeSendRows(pressed, [old, reply, later], taken, new Set(), true);
  expect(answered.messages.map(messageKey)).toEqual([old.id, message.id, reply.id, later.id]);
  return { answered, later, message, next, reply, waiting };
}

test("a Send the session took waits no more once the reconnect replay no longer holds its turn", () => {
  const { answered, later, message, next, reply, waiting } = answeredSend();
  // The replay keeps only the conversation's newest entries.
  const replayedIds = new Set([reply.id, later.id]);
  const replayed = placeSendRows(answered, [reply, later], waiting, replayedIds, true);
  expect(replayed.messages.map(messageKey)).toEqual([message.id, reply.id, later.id]);
  const continued = placeSendRows(replayed, [reply, later, next], waiting, replayedIds, true);
  expect(continued.messages.map(messageKey)).toEqual([message.id, reply.id, later.id, next.id]);
});

test("a Send the session took waits no more once the conversation is cleared", () => {
  const { answered, message, next, waiting } = answeredSend();
  const cleared = placeSendRows(answered, [], waiting, new Set(), true);
  expect(cleared.messages.map(messageKey)).toEqual([message.id]);
  const continued = placeSendRows(cleared, [next], waiting, new Set(), true);
  expect(continued.messages.map(messageKey)).toEqual([message.id, next.id]);
});

test("lost echo: an answer drawn above the waiting Send moves below it when the turn arrives", () => {
  const { history, message, pressed, taken, waiting } = waitingSend();
  const context = streamed("envoy-answers-sent", 560, 2);
  const answer = streamed("answer to the Send", 600, 4, "assistant");
  const rows = [history, context, answer];

  // The Send's turn frame was lost live, so its answer arrives while the Send still waits.
  const arrived = placeSendRows(pressed, rows, waiting, new Set(), true);
  expect(arrived.messages.map(messageKey)).toEqual([history.id, context.id, answer.id, message.id]);
  // The reconnect replay brings the turn.
  const replayedIds = new Set(rows.map(({ id }) => id));
  const settled = placeSendRows(arrived, rows, taken, replayedIds, true);
  expect(settled.messages.map(messageKey)).toEqual([history.id, context.id, message.id, answer.id]);
});

test("lost echo: an answer drawn above the waiting Send moves below it and stops above the next Send", () => {
  const history = streamed("history", 10, 1);
  const s1: KeyedMessage = { content: "S1", id: sendRowId("s1"), role: "user" };
  const s2: KeyedMessage = { content: "S2", id: sendRowId("s2"), role: "user" };
  const s1Waits: TranscriptSend = { awaitsTurn: true, message: s1 };
  const waiting = new Map<string, TranscriptSend>([
    [s1.id, s1Waits],
    [s2.id, { awaitsTurn: true, message: s2 }],
  ]);
  const s1Turn = { at: start + 20, id: "S1's turn", sequence: 2 };
  const s2Turn = { at: start + 30, id: "S2's turn", sequence: 4 };
  const s2Taken: TranscriptSend = { message: s2, stream: s2Turn };
  const s2First = new Map([
    [s1.id, s1Waits],
    [s2.id, s2Taken],
  ]);
  const bothTaken = new Map<string, TranscriptSend>([
    [s1.id, { message: s1, stream: s1Turn }],
    [s2.id, s2Taken],
  ]);
  const s1Reply = streamed("reply-s1", 25, 3, "assistant");
  const s2Reply = streamed("reply-s2", 35, 5, "assistant");
  const rows = [history, s1Reply, s2Reply];
  const ready = placeSendRows(null, [history], new Map(), new Set(), true);
  const pressedS1 = placeSendRows(ready, [history], new Map([[s1.id, s1Waits]]), new Set(), true);
  const pressed = placeSendRows(pressedS1, [history], waiting, new Set(), true);
  expect(pressed.messages.map(messageKey)).toEqual([history.id, s1.id, s2.id]);

  // S1's turn frame was lost live, so S1 still waits while the session takes S2.
  const taken = placeSendRows(pressed, [history], s2First, new Set(), true);
  expect(taken.messages.map(messageKey)).toEqual([history.id, s1.id, s2.id]);
  const arrived = placeSendRows(taken, rows, s2First, new Set(), true);
  expect(arrived.messages.map(messageKey)).toEqual([
    history.id,
    s1Reply.id,
    s1.id,
    s2.id,
    s2Reply.id,
  ]);
  const replayedIds = new Set(rows.map(({ id }) => id));
  const settled = placeSendRows(arrived, rows, bothTaken, replayedIds, true);
  expect(settled.messages.map(messageKey)).toEqual([
    history.id,
    s1.id,
    s1Reply.id,
    s2.id,
    s2Reply.id,
  ]);
});

/** A Send S1 and a later Aside A2 wait. Oh My Pi takes the later Aside before S1, and the frame of
 *  A2's turn is lost live, so A2 still waits when its reply arrives. */
function lostAsideTurn() {
  const history = streamed("history", 10, 1);
  const s1: KeyedMessage = { content: "S1", id: sendRowId("s1"), role: "user" };
  const a2: KeyedMessage = { content: "A2", id: sendRowId("a2"), role: "user" };
  const s1Waits: TranscriptSend = { awaitsTurn: true, message: s1 };
  const a2Waits: TranscriptSend = { awaitsTurn: true, message: a2 };
  const waiting = new Map<string, TranscriptSend>([
    [s1.id, s1Waits],
    [a2.id, a2Waits],
  ]);
  const a2Turn = { at: start + 20, id: "A2's turn", sequence: 2 };
  const s1Turn = { at: start + 30, id: "S1's turn", sequence: 4 };
  const a2Taken: TranscriptSend = { message: a2, stream: a2Turn };
  const s1Taken: TranscriptSend = { message: s1, stream: s1Turn };
  const bothTaken = new Map<string, TranscriptSend>([
    [s1.id, s1Taken],
    [a2.id, a2Taken],
  ]);
  const a2Reply = streamed("reply-a2", 25, 3, "assistant");
  const rows = [history, a2Reply];
  const ready = placeSendRows(null, [history], new Map(), new Set(), true);
  const pressedS1 = placeSendRows(ready, [history], new Map([[s1.id, s1Waits]]), new Set(), true);
  const pressed = placeSendRows(pressedS1, [history], waiting, new Set(), true);
  expect(pressed.messages.map(messageKey)).toEqual([history.id, s1.id, a2.id]);
  const arrived = placeSendRows(pressed, rows, waiting, new Set(), true);
  expect(arrived.messages.map(messageKey)).toEqual([history.id, a2Reply.id, s1.id, a2.id]);
  const replayedIds = new Set(rows.map(({ id }) => id));
  return {
    a2,
    a2Reply,
    a2Taken,
    a2Waits,
    arrived,
    bothTaken,
    history,
    replayedIds,
    rows,
    s1,
    s1Taken,
    s1Waits,
  };
}

test("lost echo: the answer to a later Aside taken first moves from above the waiting Send to below the Aside", () => {
  const { a2, a2Reply, a2Taken, arrived, bothTaken, history, replayedIds, rows, s1, s1Waits } =
    lostAsideTurn();
  const a2First = new Map([
    [s1.id, s1Waits],
    [a2.id, a2Taken],
  ]);
  const s1Reply = streamed("reply-s1", 35, 5, "assistant");

  // The reconnect replay brings A2's turn while S1 still waits.
  const repaired = placeSendRows(arrived, rows, a2First, replayedIds, true);
  expect(repaired.messages.map(messageKey)).toEqual([history.id, s1.id, a2.id, a2Reply.id]);
  const s1Taken = placeSendRows(repaired, rows, bothTaken, new Set(), true);
  expect(s1Taken.messages.map(messageKey)).toEqual([history.id, s1.id, a2.id, a2Reply.id]);
  const s1Answered = placeSendRows(s1Taken, [...rows, s1Reply], bothTaken, new Set(), true);
  expect(s1Answered.messages.map(messageKey)).toEqual([
    history.id,
    s1.id,
    a2.id,
    a2Reply.id,
    s1Reply.id,
  ]);
});

test("lost echo: the answer to a later Aside taken first moves below the Aside when the replay brings both lost turns", () => {
  const { a2, a2Reply, arrived, bothTaken, history, replayedIds, rows, s1 } = lostAsideTurn();

  // The frame of S1's turn, after the reply, is lost live too, so the reconnect replay brings both
  // turns in one placement.
  const repaired = placeSendRows(arrived, rows, bothTaken, replayedIds, true);
  expect(repaired.messages.map(messageKey)).toEqual([history.id, s1.id, a2.id, a2Reply.id]);
});

test("lost echo: the answer to a later Aside taken first moves below the Aside when the earlier Send's turn and reply arrived live before the replay", () => {
  const { a2, a2Reply, a2Waits, arrived, bothTaken, history, rows, s1, s1Taken } = lostAsideTurn();
  const s1First = new Map([
    [s1.id, s1Taken],
    [a2.id, a2Waits],
  ]);
  const s1Reply = streamed("reply-s1", 35, 5, "assistant");
  const answeredRows = [...rows, s1Reply];

  // S1's turn reaches the view live while A2 still waits for its lost turn.
  const s1Live = placeSendRows(arrived, rows, s1First, new Set(), true);
  expect(s1Live.messages.map(messageKey)).toEqual([history.id, a2Reply.id, s1.id, a2.id]);
  const s1Answered = placeSendRows(s1Live, answeredRows, s1First, new Set(), true);
  expect(s1Answered.messages.map(messageKey)).toEqual([
    history.id,
    a2Reply.id,
    s1.id,
    s1Reply.id,
    a2.id,
  ]);
  // The reconnect replay then brings A2's turn, earlier than S1's turn that the view already has.
  const replayedIds = new Set(answeredRows.map(({ id }) => id));
  const repaired = placeSendRows(s1Answered, answeredRows, bothTaken, replayedIds, true);
  expect(repaired.messages.map(messageKey)).toEqual([
    history.id,
    s1.id,
    a2.id,
    a2Reply.id,
    s1Reply.id,
  ]);
  expect(repaired.messages).toEqual(
    placeSendRows(null, answeredRows, bothTaken, replayedIds, true).messages
  );
});

/** Sends S1 and S2 and a later Aside A3 wait. Oh My Pi takes S1, then the Aside before S2, and the
 *  frames of both turns are lost live, so both still wait when A3's reply arrives. */
function lostTurnsAroundWaitingSend() {
  const history = streamed("history", 10, 1);
  const s1: KeyedMessage = { content: "S1", id: sendRowId("s1"), role: "user" };
  const s2: KeyedMessage = { content: "S2", id: sendRowId("s2"), role: "user" };
  const a3: KeyedMessage = { content: "A3", id: sendRowId("a3"), role: "user" };
  const s1Waits: TranscriptSend = { awaitsTurn: true, message: s1 };
  const s2Waits: TranscriptSend = { awaitsTurn: true, message: s2 };
  const a3Waits: TranscriptSend = { awaitsTurn: true, message: a3 };
  const s1Turn = { at: start + 20, id: "S1's turn", sequence: 2 };
  const a3Turn = { at: start + 30, id: "A3's turn", sequence: 3 };
  const s1Taken: TranscriptSend = { message: s1, stream: s1Turn };
  const a3Taken: TranscriptSend = { message: a3, stream: a3Turn };
  const reply = streamed("reply-a3", 40, 4, "assistant");
  const rows = [history, reply];
  const ready = placeSendRows(null, [history], new Map(), new Set(), true);
  const pressedS1 = placeSendRows(ready, [history], new Map([[s1.id, s1Waits]]), new Set(), true);
  const s1AndS2 = new Map([
    [s1.id, s1Waits],
    [s2.id, s2Waits],
  ]);
  const pressedS2 = placeSendRows(pressedS1, [history], s1AndS2, new Set(), true);
  const waiting = new Map([...s1AndS2, [a3.id, a3Waits]]);
  const pressed = placeSendRows(pressedS2, [history], waiting, new Set(), true);
  expect(pressed.messages.map(messageKey)).toEqual([history.id, s1.id, s2.id, a3.id]);
  const arrived = placeSendRows(pressed, rows, waiting, new Set(), true);
  expect(arrived.messages.map(messageKey)).toEqual([history.id, reply.id, s1.id, s2.id, a3.id]);
  const replayedIds = new Set(rows.map(({ id }) => id));
  return {
    a3,
    a3Taken,
    a3Waits,
    arrived,
    history,
    replayedIds,
    reply,
    rows,
    s1,
    s1Taken,
    s1Waits,
    s2,
    s2Waits,
  };
}

test("lost echo: the answer to a later Aside taken first moves below the Aside past an earlier Send that still waits", () => {
  const { a3, a3Taken, arrived, history, replayedIds, reply, rows, s1, s1Taken, s2, s2Waits } =
    lostTurnsAroundWaitingSend();
  const s2Waiting = new Map([
    [s1.id, s1Taken],
    [s2.id, s2Waits],
    [a3.id, a3Taken],
  ]);

  // The reconnect replay brings the turns of S1 and A3 while S2 still waits.
  const repaired = placeSendRows(arrived, rows, s2Waiting, replayedIds, true);
  expect(repaired.messages.map(messageKey)).toEqual([history.id, s1.id, s2.id, a3.id, reply.id]);
});

test("lost echo: the answer to a later Aside taken first moves below the Aside past an earlier Send whose later turn arrived live before the replay", () => {
  const {
    a3,
    a3Taken,
    a3Waits,
    arrived,
    history,
    replayedIds,
    reply,
    rows,
    s1,
    s1Taken,
    s1Waits,
    s2,
  } = lostTurnsAroundWaitingSend();
  const s2Turn = { at: start + 50, id: "S2's turn", sequence: 5 };
  const s2Taken: TranscriptSend = { message: s2, stream: s2Turn };
  const s2Live = new Map([
    [s1.id, s1Waits],
    [s2.id, s2Taken],
    [a3.id, a3Waits],
  ]);
  const allTaken = new Map([
    [s1.id, s1Taken],
    [s2.id, s2Taken],
    [a3.id, a3Taken],
  ]);

  // S2's turn, after the reply, reaches the view live while S1 and A3 still wait for theirs.
  const s2Arrived = placeSendRows(arrived, rows, s2Live, new Set(), true);
  expect(s2Arrived.messages.map(messageKey)).toEqual([history.id, reply.id, s1.id, s2.id, a3.id]);
  const repaired = placeSendRows(s2Arrived, rows, allTaken, replayedIds, true);
  expect(repaired.messages.map(messageKey)).toEqual([history.id, s1.id, s2.id, a3.id, reply.id]);
});

test.each([
  ["no later Send waits", false],
  ["a later Send waits", true],
] as const)(
  "a drawn row above a taken Send keeps its side when a corrected publisher order puts it past the Send's turn and %s",
  (_, laterWaits) => {
    const history = streamed("history", 10, 1);
    const one: KeyedMessage = { content: "Send", id: sendRowId("one"), role: "user" };
    const two: KeyedMessage = { content: "Later", id: sendRowId("two"), role: "user" };
    const steer: TranscriptSend = { awaitsTurn: true, message: one };
    const later: readonly (readonly [string, TranscriptSend])[] = laterWaits
      ? [[two.id, { awaitsTurn: true, message: two }]]
      : [];
    const laterIds = later.map(([id]) => id);
    const turn = { at: start + 20, id: "turn", order: 10, sequence: 2 };
    const taken = new Map<string, TranscriptSend>([
      [one.id, { message: one, stream: turn }],
      ...later,
    ]);
    const row = ordered("row", 20, 3, 5);
    const corrected = ordered("row", 20, 3, 15);
    const ready = placeSendRows(null, [history], new Map(), new Set(), true);
    const steered = placeSendRows(ready, [history], new Map([[one.id, steer]]), new Set(), true);
    const waiting = new Map<string, TranscriptSend>([[one.id, steer], ...later]);
    const pressed = placeSendRows(steered, [history], waiting, new Set(), true);
    const oneTaken = placeSendRows(pressed, [history], taken, new Set(), true);
    expect(oneTaken.messages.map(messageKey)).toEqual([history.id, one.id, ...laterIds]);

    const drawn = placeSendRows(oneTaken, [history, row], taken, new Set(), true);
    expect(drawn.messages.map(messageKey)).toEqual([history.id, row.id, one.id, ...laterIds]);
    expect(drawn.awaiting).toEqual(new Set(laterIds));
    // Only a take moves a drawn row across a Send, and `one` took its turn before the row was drawn.
    const reordered = placeSendRows(drawn, [history, corrected], taken, new Set(), true);
    expect(reordered.messages.map(messageKey)).toEqual([history.id, row.id, one.id, ...laterIds]);
  }
);

test("lost echo: a take carries a drawn row across a later Send taken live, whose turn a corrected publisher order put the row past, as a fresh placement does", () => {
  const history = streamed("history", 10, 1);
  const s1: KeyedMessage = { content: "S1", id: sendRowId("s1"), role: "user" };
  const s2: KeyedMessage = { content: "S2", id: sendRowId("s2"), role: "user" };
  const s1Waits: TranscriptSend = { awaitsTurn: true, message: s1 };
  const waiting = new Map<string, TranscriptSend>([
    [s1.id, s1Waits],
    [s2.id, { awaitsTurn: true, message: s2 }],
  ]);
  const s1Turn = { at: start + 20, id: "S1's turn", order: 10, sequence: 2 };
  const s2Turn = { at: start + 20, id: "S2's turn", order: 30, sequence: 4 };
  const s2Taken: TranscriptSend = { message: s2, stream: s2Turn };
  const s2Live = new Map([
    [s1.id, s1Waits],
    [s2.id, s2Taken],
  ]);
  const bothTaken = new Map<string, TranscriptSend>([
    [s1.id, { message: s1, stream: s1Turn }],
    [s2.id, s2Taken],
  ]);
  const row = ordered("R", 20, 3, 20);
  const corrected = ordered("R", 20, 3, 40);
  const ready = placeSendRows(null, [history], new Map(), new Set(), true);
  const pressedS1 = placeSendRows(ready, [history], new Map([[s1.id, s1Waits]]), new Set(), true);
  const pressed = placeSendRows(pressedS1, [history], waiting, new Set(), true);
  // S1's turn frame is lost live, so S1 still waits when the row arrives.
  const drawn = placeSendRows(pressed, [history, row], waiting, new Set(), true);
  expect(drawn.messages.map(messageKey)).toEqual([history.id, row.id, s1.id, s2.id]);

  const s2Arrived = placeSendRows(drawn, [history, row], s2Live, new Set(), true);
  expect(s2Arrived.messages.map(messageKey)).toEqual([history.id, row.id, s1.id, s2.id]);
  const rows = [history, corrected];
  const reordered = placeSendRows(s2Arrived, rows, s2Live, new Set(), true);
  expect(reordered.messages.map(messageKey)).toEqual([history.id, row.id, s1.id, s2.id]);
  // The reconnect replay brings S1's lost turn.
  const replayedIds = new Set(rows.map(({ id }) => id));
  const repaired = placeSendRows(reordered, rows, bothTaken, replayedIds, true);
  expect(repaired.messages.map(messageKey)).toEqual([history.id, s1.id, s2.id, row.id]);
  expect(repaired.messages).toEqual(
    placeSendRows(null, rows, bothTaken, replayedIds, true).messages
  );
});

test("a Send the session takes as no turn of its own keeps its press placement", () => {
  const { history, message } = waitingSend();
  // A BTW never becomes the session's turn, so its row does not wait for one.
  const btw = new Map<string, TranscriptSend>([[message.id, { message }]]);
  const newer = streamed("newer row", 560, 2);
  const ready = placeSendRows(null, [history], new Map(), new Set(), true);
  const pressed = placeSendRows(ready, [history], btw, new Set(), true);

  const arrived = placeSendRows(pressed, [history, newer], btw, new Set(), true);
  expect(arrived.messages.map(messageKey)).toEqual([history.id, message.id, newer.id]);
});

test("a row streamed while a Send waits for its turn goes above that Send, not below a later BTW", () => {
  const history = streamed("history", 10, 1);
  const one: KeyedMessage = { content: "Send", id: sendRowId("one"), role: "user" };
  const btw: KeyedMessage = { content: "BTW", id: sendRowId("btw"), role: "user" };
  const steer: TranscriptSend = { awaitsTurn: true, message: one };
  const btwSend: TranscriptSend = { message: btw };
  const waiting = new Map([
    [one.id, steer],
    [btw.id, btwSend],
  ]);
  const turn = { at: start + 30, id: "the steer's turn", sequence: 3 };
  const taken = new Map<string, TranscriptSend>([
    [one.id, { message: one, stream: turn }],
    [btw.id, btwSend],
  ]);
  const beforeTurn = streamed("before-first-turn", 20, 2);
  const afterTake = streamed("after the take", 40, 4);
  const ready = placeSendRows(null, [history], new Map(), new Set(), true);
  const steered = placeSendRows(ready, [history], new Map([[one.id, steer]]), new Set(), true);
  const pressed = placeSendRows(steered, [history], waiting, new Set(), true);
  expect(pressed.messages.map(messageKey)).toEqual([history.id, one.id, btw.id]);

  const arrived = placeSendRows(pressed, [history, beforeTurn], waiting, new Set(), true);
  expect(arrived.messages.map(messageKey)).toEqual([history.id, beforeTurn.id, one.id, btw.id]);
  const settled = placeSendRows(arrived, [history, beforeTurn], taken, new Set(), true);
  expect(settled.messages.map(messageKey)).toEqual([history.id, beforeTurn.id, one.id, btw.id]);
  const later = placeSendRows(settled, [history, beforeTurn, afterTake], taken, new Set(), true);
  expect(later.messages.map(messageKey)).toEqual([
    history.id,
    beforeTurn.id,
    one.id,
    btw.id,
    afterTake.id,
  ]);
});

test("a row streamed while a Send waits for its turn goes below a later Aside only when it follows the Aside's turn", () => {
  const history = streamed("history", 10, 1);
  const one: KeyedMessage = { content: "Send", id: sendRowId("one"), role: "user" };
  const aside: KeyedMessage = { content: "Aside", id: sendRowId("aside"), role: "user" };
  const steer: TranscriptSend = { awaitsTurn: true, message: one };
  const waiting = new Map<string, TranscriptSend>([
    [one.id, steer],
    [aside.id, { awaitsTurn: true, message: aside }],
  ]);
  // Oh My Pi takes an Aside at the next step boundary and releases steers one per step, so it can
  // take the later Aside first.
  const asideTurn = { at: start + 20, id: "the Aside's turn", sequence: 3 };
  const takenAside: TranscriptSend = { message: aside, stream: asideTurn };
  const asideFirst = new Map([
    [one.id, steer],
    [aside.id, takenAside],
  ]);
  const steerTurn = { at: start + 30, id: "the steer's turn", sequence: 5 };
  const bothTaken = new Map<string, TranscriptSend>([
    [one.id, { message: one, stream: steerTurn }],
    [aside.id, takenAside],
  ]);
  // Oh My Pi writes its context row (`envoy-answers-sent`) before the Aside's turn, and the row
  // can reach the view with the take.
  const context = streamed("envoy-answers-sent", 15, 2);
  const asideReply = streamed("reply to the Aside", 25, 4, "assistant");
  const steerReply = streamed("reply to the Send", 35, 6, "assistant");
  const ready = placeSendRows(null, [history], new Map(), new Set(), true);
  const steered = placeSendRows(ready, [history], new Map([[one.id, steer]]), new Set(), true);
  const pressed = placeSendRows(steered, [history], waiting, new Set(), true);
  expect(pressed.messages.map(messageKey)).toEqual([history.id, one.id, aside.id]);

  // Neither stored message is drawn yet, so both Sends keep their press places.
  const asideTaken = placeSendRows(pressed, [history, context], asideFirst, new Set(), true);
  expect(asideTaken.messages.map(messageKey)).toEqual([history.id, context.id, one.id, aside.id]);
  const rows = [history, context, asideReply];
  const asideAnswered = placeSendRows(asideTaken, rows, asideFirst, new Set(), true);
  expect(asideAnswered.messages.map(messageKey)).toEqual([
    history.id,
    context.id,
    one.id,
    aside.id,
    asideReply.id,
  ]);
  const steerTaken = placeSendRows(asideAnswered, rows, bothTaken, new Set(), true);
  expect(steerTaken.messages.map(messageKey)).toEqual([
    history.id,
    context.id,
    one.id,
    aside.id,
    asideReply.id,
  ]);
  const steerAnswered = placeSendRows(
    steerTaken,
    [...rows, steerReply],
    bothTaken,
    new Set(),
    true
  );
  expect(steerAnswered.messages.map(messageKey)).toEqual([
    history.id,
    context.id,
    one.id,
    aside.id,
    asideReply.id,
    steerReply.id,
  ]);
});

test("binding ends a Send's press place: a later Aside taken first goes above the earlier waiting Send with its reply, under the same row keys", () => {
  const history = streamed("history", 10, 1);
  const one: KeyedMessage = { content: "Send", id: sendRowId("one"), role: "user" };
  const aside: KeyedMessage = { content: "Aside", id: sendRowId("aside"), role: "user" };
  const steer: TranscriptSend = { awaitsTurn: true, message: one };
  const asideTurn = { at: start + 20, id: "the Aside's turn", sequence: 2 };
  const asideReply = streamed("reply to the Aside", 25, 3, "assistant");
  const pending = new Map<string, TranscriptSend>([
    [one.id, steer],
    [aside.id, { message: aside, stream: asideTurn }],
  ]);
  const ready = placeSendRows(null, [history], new Map(), new Set(), true);
  const steered = placeSendRows(ready, [history], new Map([[one.id, steer]]), new Set(), true);
  const pressed = placeSendRows(steered, [history], pending, new Set(), true);
  const answered = placeSendRows(pressed, [history, asideReply], pending, new Set(), true);
  expect(answered.messages.map(messageKey)).toEqual([history.id, one.id, aside.id, asideReply.id]);

  const drawn = new Map<string, TranscriptSend>([
    [one.id, { ...steer, bound: true }],
    [aside.id, { bound: true, message: aside, stream: asideTurn }],
  ]);
  const bound = placeSendRows(answered, [history, asideReply], drawn, new Set(), true);
  expect(bound.messages.map(messageKey)).toEqual([history.id, aside.id, asideReply.id, one.id]);
  expect(bound.messages.map(({ id }) => id).sort()).toEqual(
    answered.messages.map(({ id }) => id).sort()
  );
  expect(bound.awaiting).toEqual(new Set([one.id]));
});

/** A stored row as the stored read draws it, at `ms` past `start`. */
function storedRow(id: string, ms: number, role: "assistant" | "user" = "user"): TranscriptMessage {
  const at = new Date(start + ms);
  return { content: id, createdAt: at, id, role, storedAt: at.toISOString() };
}

test("a bound Send with no take follows every streamed row and each stored row written before it, while a reload draws it at its stored time", () => {
  const older = storedRow("dispatch:older", 5);
  const streamedRow = streamed("streamed after the press", 20, 1, "assistant");
  const reply = storedRow("dispatch:reply", 30, "assistant");
  const message: KeyedMessage = { content: "Send", id: sendRowId("untaken"), role: "user" };
  const storedAt = new Date(start + 12).toISOString();
  const untaken: TranscriptSend = {
    awaitsTurn: true,
    bound: true,
    message: { ...message, createdAt: new Date(start + 12), storedAt },
    storedAt,
  };
  const rows = [older, streamedRow, reply];
  const live = placeSendRows(null, rows, new Map([[message.id, untaken]]), new Set(), true);
  expect(live.messages.map(messageKey)).toEqual([older.id, streamedRow.id, message.id, reply.id]);
  expect(live.awaiting).toEqual(new Set([message.id]));
  // A reload draws the stored message, with no take, at its stored time.
  const reloaded = placeSendRows(null, [...rows, untaken.message], new Map(), new Set(), true);
  expect(reloaded.messages.map(messageKey)).toEqual([
    older.id,
    message.id,
    streamedRow.id,
    reply.id,
  ]);
});

test("a bound BTW, which takes no turn, stands at its stored time as a reload draws it", () => {
  const older = storedRow("dispatch:older", 5);
  const streamedRow = streamed("streamed after the press", 20, 1, "assistant");
  const message: KeyedMessage = { content: "BTW", id: sendRowId("btw"), role: "user" };
  const storedAt = new Date(start + 12).toISOString();
  const btw: TranscriptSend = {
    bound: true,
    message: { ...message, createdAt: new Date(start + 12), storedAt },
    storedAt,
  };
  const live = placeSendRows(
    null,
    [older, streamedRow],
    new Map([[message.id, btw]]),
    new Set(),
    true
  );
  const reloaded = placeSendRows(
    null,
    [older, btw.message, streamedRow],
    new Map(),
    new Set(),
    true
  );
  expect(live.messages.map(messageKey)).toEqual([older.id, message.id, streamedRow.id]);
  expect(live.messages.map(messageKey)).toEqual(reloaded.messages.map(messageKey));
  expect(live.awaiting).toEqual(new Set());
});

test("after storage binds, a later Aside and its reply precede an earlier waiting Send in take order", () => {
  const history = streamed("history", 10, 1);
  const one: KeyedMessage = { content: "Send", id: sendRowId("one"), role: "user" };
  const aside: KeyedMessage = { content: "Aside", id: sendRowId("aside"), role: "user" };
  const steer: TranscriptSend = { awaitsTurn: true, bound: true, message: one };
  const waiting = new Map<string, TranscriptSend>([
    [one.id, steer],
    [aside.id, { awaitsTurn: true, bound: true, message: aside }],
  ]);
  // Oh My Pi takes an Aside at the next step boundary and releases steers one per step, so it can
  // take the later Aside first.
  const asideTurn = { at: start + 20, id: "the Aside's turn", sequence: 3 };
  const takenAside: TranscriptSend = { bound: true, message: aside, stream: asideTurn };
  const asideFirst = new Map([
    [one.id, steer],
    [aside.id, takenAside],
  ]);
  const steerTurn = { at: start + 30, id: "the steer's turn", sequence: 5 };
  const bothTaken = new Map<string, TranscriptSend>([
    [one.id, { bound: true, message: one, stream: steerTurn }],
    [aside.id, takenAside],
  ]);
  // Oh My Pi writes its context row (`envoy-answers-sent`) before the Aside's turn, and the row
  // can reach the view with the take.
  const context = streamed("envoy-answers-sent", 15, 2);
  const asideReply = streamed("reply to the Aside", 25, 4, "assistant");
  const steerReply = streamed("reply to the Send", 35, 6, "assistant");
  const ready = placeSendRows(null, [history], new Map(), new Set(), true);
  const steered = placeSendRows(ready, [history], new Map([[one.id, steer]]), new Set(), true);
  const pressed = placeSendRows(steered, [history], waiting, new Set(), true);
  expect(pressed.messages.map(messageKey)).toEqual([history.id, one.id, aside.id]);

  const asideTaken = placeSendRows(pressed, [history, context], asideFirst, new Set(), true);
  expect(asideTaken.messages.map(messageKey)).toEqual([history.id, context.id, aside.id, one.id]);
  const rows = [history, context, asideReply];
  const asideAnswered = placeSendRows(asideTaken, rows, asideFirst, new Set(), true);
  expect(asideAnswered.messages.map(messageKey)).toEqual([
    history.id,
    context.id,
    aside.id,
    asideReply.id,
    one.id,
  ]);
  const steerTaken = placeSendRows(asideAnswered, rows, bothTaken, new Set(), true);
  expect(steerTaken.messages.map(messageKey)).toEqual([
    history.id,
    context.id,
    aside.id,
    asideReply.id,
    one.id,
  ]);
  const steerAnswered = placeSendRows(
    steerTaken,
    [...rows, steerReply],
    bothTaken,
    new Set(),
    true
  );
  expect(steerAnswered.messages.map(messageKey)).toEqual([
    history.id,
    context.id,
    aside.id,
    asideReply.id,
    one.id,
    steerReply.id,
  ]);
  // Reload has the same known messages, not the local press slots.
  const reloaded = placeSendRows(
    null,
    [
      history,
      context,
      { ...aside, stream: asideTurn },
      asideReply,
      { ...one, stream: steerTurn },
      steerReply,
    ],
    new Map(),
    new Set(),
    true
  );
  expect(steerAnswered.messages.map(messageKey)).toEqual(reloaded.messages.map(messageKey));
});

test.each([
  ["a Send waiting for its turn", true],
  ["a BTW", false],
] as const)(
  "a corrected publisher order redraws the rows above %s as a fresh placement does",
  (_, waits) => {
    const message: KeyedMessage = { content: "Send", id: sendRowId("press"), role: "user" };
    const send: TranscriptSend = waits ? { awaitsTurn: true, message } : { message };
    const local = new Map([[message.id, send]]);
    const a = ordered("A", 100, 1, 10);
    const b = ordered("B", 100, 2, 20);
    const corrected = ordered("B", 100, 2, 9);
    const replayedIds = new Set([a.id, b.id]);
    const ready = placeSendRows(null, [a, b], new Map(), replayedIds, true);
    const pressed = placeSendRows(ready, [a, b], local, replayedIds, true);
    expect(pressed.messages.map(messageKey)).toEqual([a.id, b.id, message.id]);

    const live = placeSendRows(pressed, [a, corrected], local, replayedIds, true);
    expect(live.messages.map(messageKey)).toEqual([b.id, a.id, message.id]);
    expect(live.messages).toEqual(
      placeSendRows(null, [a, corrected], local, replayedIds, true).messages
    );
  }
);

test("a row of a drawn row's millisecond that the reconnect replay brings goes above it in stream order", () => {
  const message: KeyedMessage = { content: "Send", id: sendRowId("press"), role: "user" };
  const local = new Map<string, TranscriptSend>([[message.id, { awaitsTurn: true, message }]]);
  const drawn = ordered("A", 100, 2, 20);
  const older = ordered("C", 100, 1, 10);
  const ready = placeSendRows(null, [drawn], new Map(), new Set(), true);
  const pressed = placeSendRows(ready, [drawn], local, new Set(), true);
  expect(pressed.messages.map(messageKey)).toEqual([drawn.id, message.id]);

  const replayedIds = new Set([drawn.id, older.id]);
  const replayed = placeSendRows(pressed, [drawn, older], local, replayedIds, true);
  expect(replayed.messages.map(messageKey)).toEqual([older.id, drawn.id, message.id]);
});

/** A small seeded generator (mulberry32), so a failing run repeats from its seed alone. */
function mulberry32(seed: number): () => number {
  let state = seed;
  return () => {
    state = (state + 0x6d2b79f5) | 0;
    let mixed = Math.imul(state ^ (state >>> 15), 1 | state);
    mixed = (mixed + Math.imul(mixed ^ (mixed >>> 7), 61 | mixed)) ^ mixed;
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4294967296;
  };
}

type SendKind = MessageDeliveryMode | "refused";

const turnTaking = (kind: SendKind) => kind === "steer" || kind === "aside";

/** What the session writes and the person presses, in the order it happens. */
type Emission =
  | {
      readonly t: "row";
      readonly id: string;
      readonly role: "assistant" | "user";
      readonly stream: StreamPosition;
    }
  | { readonly t: "turn"; readonly send: number; readonly stream: StreamPosition }
  | { readonly t: "press"; readonly send: number }
  | { readonly t: "correct"; readonly id: string; readonly order: number }
  | { readonly t: "clear" };

/** How the view gets it: one emission live, a reconnect replay of the session's ring from its
 *  oldest entry `from` through `upto`, or the end of a Send's wait with no turn. */
type Arrival =
  | { readonly a: "live"; readonly index: number }
  | { readonly a: "replay"; readonly from: number; readonly upto: number }
  | { readonly a: "end"; readonly send: number };

interface SeededConfig {
  readonly name: string;
  /** The share of turn frames the view loses live, for a reconnect replay to bring. */
  readonly lostTurns: number;
  /** The share of rows but the first that the view loses live. */
  readonly lostRows: number;
  /** The fewest reconnect replays at random moments; half the runs have one more. */
  readonly replays: number;
  /** Turn frames that reach the view after rows that follow them: a deferred bind. */
  readonly late: boolean;
  /** Corrected publisher orders of drawn rows. */
  readonly corrected: boolean;
  /** A reconnect replay whose window no longer holds the oldest entries, a taken turn among them. */
  readonly dropped: boolean;
  /** A `conversation-cleared` after a take. */
  readonly cleared: boolean;
}

const everyFrameLive = {
  cleared: false,
  corrected: false,
  dropped: false,
  late: false,
  lostRows: 0,
  lostTurns: 0,
  replays: 0,
};
/** The disorders a live view meets that a reload never sees: turn frames and rows lost live and
 *  brought by a replay, corrected publisher orders, turn frames that arrive after rows that follow
 *  them, a replay window that drops a take, and a clear. After each one the live placement must
 *  still be the reload's. */
const SEEDED_CONFIGS: readonly SeededConfig[] = [
  { ...everyFrameLive, name: "every frame live" },
  { ...everyFrameLive, corrected: true, name: "corrected publisher orders" },
  { ...everyFrameLive, lostRows: 0.1, lostTurns: 0.8, name: "frames lost live", replays: 2 },
  {
    ...everyFrameLive,
    corrected: true,
    lostRows: 0.1,
    lostTurns: 0.8,
    name: "frames lost live and corrected publisher orders",
  },
  { ...everyFrameLive, late: true, name: "deferred binds" },
  { ...everyFrameLive, dropped: true, name: "a replay window that drops a taken turn", replays: 1 },
  { ...everyFrameLive, cleared: true, name: "a conversation clear" },
];

/** A failure names its seed: a list of that seed alone repeats the run. */
const SEEDS = Array.from({ length: 1000 }, (_, i) => 0x2501_0000 + i);

/** The session's stream order, as placement compares a row with a turn. */
function compareStream(left: StreamPosition, right: StreamPosition): number {
  return (
    left.at - right.at || (left.order ?? 0) - (right.order ?? 0) || left.sequence - right.sequence
  );
}

/** One session: up to three Sends, the takes the host allows, the rows each turn writes, and how
 *  each entry reaches the view. */
function seededSession(rand: () => number, config: SeededConfig) {
  const pick = <T>(items: readonly T[]): T => items[Math.floor(rand() * items.length)] as T;
  // Most runs hold three Sends that take turns, whose orders are the ones to place.
  const count = rand();
  const kinds = Array.from({ length: count < 0.7 ? 3 : count < 0.95 ? 2 : 1 }, (): SendKind => {
    const kind = rand();
    return kind < 0.45 ? "steer" : kind < 0.9 ? "aside" : kind < 0.95 ? "btw" : "refused";
  });
  // The host releases steers one per step in press order and takes an Aside at the next step
  // boundary, so an Aside can go before an earlier steer. Some Sends are never taken.
  const steers = kinds.flatMap((kind, k) => (kind === "steer" && rand() < 0.85 ? [k] : []));
  const asides = kinds.flatMap((kind, k) => (kind === "aside" && rand() < 0.85 ? [k] : []));
  const takes: number[] = [];
  while (steers.length > 0 || asides.length > 0) {
    const aside = asides.length > 0 && (steers.length === 0 || rand() < 0.75);
    takes.push((aside ? asides : steers).shift() as number);
  }

  let ms = start;
  let sequence = 0;
  // Half the entries share the millisecond of the one before, where the publisher's order sorts
  // them and a corrected order can put a row past a turn.
  const position = (id: string): StreamPosition => {
    if (rand() < 0.5) ms += 10;
    sequence++;
    return { at: ms, id, order: 10 * sequence, sequence };
  };
  const sessionRow = (id: string, role: "assistant" | "user"): Emission => ({
    id,
    role,
    stream: position(id),
    t: "row",
  });
  const emissions: Emission[] = [sessionRow("history", "user")];
  // Rows of an earlier assistant turn, still running when the person presses.
  const running = Math.floor(rand() * 3);
  for (let i = 1; i <= running; i++) emissions.push(sessionRow(`run${i}`, "assistant"));
  for (const k of takes) {
    // Oh My Pi writes its context row (`envoy-answers-sent`) before the person's turn.
    if (rand() < 0.5) emissions.push(sessionRow(`ctx${k}`, "user"));
    emissions.push({ send: k, stream: position(`turn${k}`), t: "turn" });
    emissions.push(sessionRow(`reply${k}`, "assistant"));
  }
  // A window drop and a clear leave rows after them to place.
  const tail = config.dropped || config.cleared ? 2 : rand() < 0.4 ? 1 : 0;
  for (let i = 0; i < tail; i++) emissions.push(sessionRow(`tail${i}`, "assistant"));
  const firstTurn = emissions.findIndex((e) => e.t === "turn");
  if (config.cleared && firstTurn !== -1) {
    const index = firstTurn + 1 + Math.floor(rand() * (emissions.length - firstTurn - 1));
    emissions.splice(index, 0, { t: "clear" });
  }

  // The person presses the Sends in order after the first row, so each press precedes its own
  // turn and each later Send's turn.
  let floor = 1;
  for (const k of kinds.keys()) {
    const turn = emissions.findIndex((e) => e.t === "turn" && e.send >= k);
    const ceiling = turn === -1 ? emissions.length : turn;
    const index = floor + Math.floor(rand() * (ceiling - floor + 1));
    emissions.splice(index, 0, { send: k, t: "press" });
    floor = index + 1;
  }

  const corrections = config.corrected ? 2 + Math.floor(rand() * 2) : 0;
  for (let correction = 0; correction < corrections; correction++) {
    const rows = emissions.flatMap((e, index) =>
      e.t === "row" && e.id !== "history" ? [{ index, row: e }] : []
    );
    if (rows.length === 0) break;
    const { index, row } = pick(rows);
    const when = index + 1 + Math.floor(rand() * (emissions.length - index));
    // A corrected order keeps the row's millisecond: it puts the row just after a later entry of
    // that millisecond, or just before an earlier one.
    const own = row.stream.order ?? 0;
    const orders = emissions
      .slice(0, when)
      .flatMap((e) =>
        (e.t === "row" || e.t === "turn") && e.stream.at === row.stream.at
          ? [e.stream.order ?? 0]
          : []
      );
    const later = orders.filter((order) => order > own);
    const earlier = orders.filter((order) => order < own);
    const forward = later.length > 0 && (earlier.length === 0 || rand() < 0.8);
    const order = forward ? pick(later) + 5 : earlier.length > 0 ? pick(earlier) - 5 : own + 5;
    emissions.splice(when, 0, { id: row.id, order, t: "correct" });
  }

  const lost = new Set<number>();
  for (const [index, e] of emissions.entries()) {
    const share =
      e.t === "turn" ? config.lostTurns : e.t === "row" && index > 0 ? config.lostRows : 0;
    if (rand() < share) lost.add(index);
  }
  const arrivals: Arrival[] = emissions.flatMap((_, index) =>
    lost.has(index) ? [] : [{ a: "live" as const, index }]
  );
  // A deferred bind: a turn reaches the view only after rows that follow it.
  for (let moves = config.late ? 2 : 0; moves > 0 && rand() >= 0.4; moves--) {
    const turns = arrivals.flatMap((x, i) =>
      x.a === "live" && emissions[x.index].t === "turn" ? [i] : []
    );
    if (turns.length === 0) break;
    const i = pick(turns);
    const [moved] = arrivals.splice(i, 1);
    arrivals.splice(i + Math.floor(rand() * (arrivals.length - i + 1)), 0, moved as Arrival);
  }
  // A reconnect replay brings every entry up to the newest one the view has had.
  const reachedBefore = (end: number) => {
    let upto = -1;
    for (const x of arrivals.slice(0, end)) {
      if (x.a === "live") upto = Math.max(upto, x.index);
      else if (x.a === "replay") upto = Math.max(upto, x.upto);
    }
    return upto;
  };
  for (let replays = config.replays + Math.floor(rand() * 2); replays > 0; replays--) {
    const at = 1 + Math.floor(rand() * arrivals.length);
    arrivals.splice(at, 0, { a: "replay", from: 0, upto: reachedBefore(at) });
  }
  if (rand() < 0.9) arrivals.push({ a: "replay", from: 0, upto: emissions.length - 1 });
  if (config.dropped) {
    const at = 1 + Math.floor(rand() * arrivals.length);
    const upto = reachedBefore(at);
    const turns = emissions.flatMap((e, index) => (e.t === "turn" && index < upto ? [index] : []));
    if (turns.length > 0) {
      arrivals.splice(at, 0, { a: "replay", from: pick(turns) + 1 + Math.floor(rand() * 2), upto });
    }
    // No later replay brings back what the window dropped.
    let oldest = 0;
    for (const [i, x] of arrivals.entries()) {
      if (x.a !== "replay") continue;
      oldest = Math.max(oldest, x.from);
      arrivals[i] = { ...x, from: oldest };
    }
  }
  // A Send the session never takes can learn that its wait ended.
  for (const [k, kind] of kinds.entries()) {
    if (!turnTaking(kind) || takes.includes(k) || rand() >= 0.6) continue;
    const press = arrivals.findIndex((x) => {
      const e = x.a === "live" ? emissions[x.index] : undefined;
      return e?.t === "press" && e.send === k;
    });
    const index = press + 1 + Math.floor(rand() * (arrivals.length - press));
    arrivals.splice(index, 0, { a: "end", send: k });
  }
  return { arrivals, emissions, kinds };
}

/** Places one seeded session after each arrival as `AgentRuntimeThread` does, and returns the
 *  first broken rule with the seed and every step, or nothing. */
function seededRun(config: SeededConfig, seed: number): string | undefined {
  const { arrivals, emissions, kinds } = seededSession(mulberry32(seed), config);
  const ids = kinds.map((_, k) => sendRowId(`S${k}`));
  const names = new Map(ids.map((id, k) => [id, `S${k}`]));
  const name = (key: string) => names.get(key) ?? key;
  const label = (e: Emission) => {
    if (e.t === "row") return e.id;
    if (e.t === "turn") return `turn of S${e.send}`;
    if (e.t === "press") return `press S${e.send} (${kinds[e.send]})`;
    if (e.t === "correct") return `correct ${e.id} to order ${e.order}`;
    return "conversation cleared";
  };

  const rows = new Map<string, StreamMessage>();
  const turns = new Map<number, StreamPosition>();
  const pressed: number[] = [];
  let replayedIds: ReadonlySet<string> = new Set<string>();
  function apply(e: Emission) {
    if (e.t === "row") {
      const { id, role, stream } = e;
      rows.set(id, { content: id, createdAt: new Date(stream.at), id, role, stream });
    } else if (e.t === "turn") {
      turns.set(e.send, e.stream);
    } else if (e.t === "correct") {
      const row = rows.get(e.id);
      if (row !== undefined) rows.set(e.id, { ...row, stream: { ...row.stream, order: e.order } });
    } else if (e.t === "clear") {
      rows.clear();
      turns.clear();
    }
  }
  // As `sendRow` builds them once the stored read draws each accepted Send: a Send or an Aside
  // with no observed take waits for one, whatever ended its direct-turn wait, since a card can
  // still take it. A refusal has no stored message and keeps its pre-binding boundary; the rows
  // above this oracle hold that window's rules.
  function local() {
    const sends = new Map<string, TranscriptSend>();
    for (const k of pressed) {
      const message: KeyedMessage = { content: `S${k}`, id: ids[k], role: "user" };
      const stream = turns.get(k);
      const waits = stream === undefined && turnTaking(kinds[k]);
      sends.set(message.id, {
        awaitsTurn: waits ? true : undefined,
        bound: kinds[k] === "refused" ? undefined : true,
        message,
        stream,
      });
    }
    return sends;
  }

  const took = new Map<string, StreamPosition>();
  let reached = -1;
  const steps: string[] = [];
  let failure: string | undefined;
  let previous = placeSendRows(null, [], new Map(), replayedIds, true);
  for (const arrival of arrivals) {
    const heldTurns = new Set(turns.keys());
    let step: string;
    let late = false;
    if (arrival.a === "live") {
      const e = emissions[arrival.index];
      late = e.t === "turn" && arrival.index < reached && !heldTurns.has(e.send);
      reached = Math.max(reached, arrival.index);
      if (e.t === "press") pressed.push(e.send);
      else apply(e);
      step = late ? `${label(e)}, late` : label(e);
    } else if (arrival.a === "replay") {
      rows.clear();
      turns.clear();
      for (let index = arrival.from; index <= arrival.upto; index++) apply(emissions[index]);
      replayedIds = new Set([...rows.keys(), ...[...turns.values()].map(({ id }) => id)]);
      reached = Math.max(reached, arrival.upto);
      step = `reconnect replay of entries ${arrival.from}..${arrival.upto}`;
    } else {
      step = `S${arrival.send}'s direct wait ends with no turn; it waits on for a take`;
    }

    const sends = local();
    const current = placeSendRows(previous, [...rows.values()], sends, replayedIds, true);
    const before = new Map(previous.messages.map((message, index) => [messageKey(message), index]));
    const keys = current.messages.map(messageKey);
    const after = new Map(keys.map((key, index) => [key, index]));
    steps.push(`${step}  →  ${keys.map(name).join(" ")}`);
    const fail = (rule: string) => {
      failure ??= `step ${steps.length} ${rule}`;
    };

    const expected = [...rows.keys(), ...pressed.map((k) => ids[k])];
    if (keys.length !== expected.length || expected.some((key) => !after.has(key))) {
      fail("draws a row or a Send twice, leaves one out, or draws one that is not there");
    }

    // A Send the session took never waits again, even once its turn frame left the conversation.
    for (const [id, send] of sends) if (send.stream !== undefined) took.set(id, send.stream);
    for (const [id, turn] of took) {
      if (current.awaiting.has(id)) fail(`lists ${name(id)} as waiting after it took its turn`);
      if ([...sends.values()].every((send) => send.bound)) {
        for (const [rowId, row] of rows) {
          if (
            !before.has(rowId) &&
            compareStream(row.stream, turn) > 0 &&
            (after.get(rowId) as number) < (after.get(id) as number)
          ) {
            fail(`draws new row ${rowId}, which follows the turn ${name(id)} took, above it`);
          }
        }
      }
    }

    // Reload oracle: the same known messages and retained take positions, with NO press slots.
    // Never-taken Sends alone may be outside transcript order after a reload.
    if ([...sends.values()].every((send) => send.bound)) {
      const known: TranscriptMessage[] = [...rows.values()];
      for (const [id, send] of sends) {
        const stream = took.get(id);
        if (stream !== undefined) known.push({ ...send.message, stream });
      }
      const reloaded = placeSendRows(null, known, new Map(), replayedIds, true);
      const reloadedKeys = reloaded.messages.map(messageKey);
      const knownIds = new Set(reloadedKeys);
      const liveKeys = keys.filter((key) => knownIds.has(key));
      if (reloadedKeys.join(" ") !== liveKeys.join(" ")) {
        fail(`differs from reload without press slots, ${reloadedKeys.map(name).join(" ")}`);
      }
      // A Send whose take this run saw keeps that take after its frame leaves the conversation.
      for (const [id, send] of sends) {
        if (!send.awaitsTurn || took.has(id)) continue;
        if (keys.slice((after.get(id) as number) + 1).some((key) => knownIds.has(key))) {
          fail(`draws a transcript row below ${name(id)}, which no take has placed`);
        }
      }
    }
    previous = current;
  }

  if (failure === undefined) return undefined;
  const where = (e: Emission) =>
    e.t === "row" || e.t === "turn" ? ` (+${e.stream.at - start} ms, order ${e.stream.order})` : "";
  return [
    `seed 0x${seed.toString(16)}, ${failure}`,
    `entries: ${emissions.map((e, index) => `${index} ${label(e)}${where(e)}`).join(", ")}`,
    ...steps.map((step, index) => `${index + 1}. ${step}`),
  ].join("\n");
}

test.each(SEEDED_CONFIGS.map((config) => [config.name, config] as const))(
  "seeded random sessions with %s draw each row and Send once, match reload without local press slots after binding, and never let a taken Send wait again",
  (_, config) => {
    const failures = SEEDS.flatMap((seed) => seededRun(config, seed) ?? []);
    expect(
      failures.length,
      `${failures.length} of ${SEEDS.length} seeds fail; the first: ${failures[0]}`
    ).toBe(0);
  }
);

test("a Send or an Aside waits for the session's turn, and a BTW, a refused Send and a write that is no message to the session wait for none", () => {
  const attempt = { attemptId: 1, requestKey: "send-key", rowKey: "send-key" } as const;
  // Whether a held send waits reads only its status, so this one carries no other field.
  const refused = { status: "refused" } as HeldSend;
  const slots: readonly (readonly [string, SendSlot])[] = [
    ["Send", { ...attempt, body: "Send", delivery: "steer", kind: "acknowledged" }],
    ["Aside", { ...attempt, delivery: "aside", held: false, kind: "bound", messageId: "aside" }],
    ["BTW", { ...attempt, body: "BTW", delivery: "btw", kind: "acknowledged" }],
    ["no message", { ...attempt, held: false, kind: "bound", messageId: "no-message" }],
    ["refused Send", { ...attempt, delivery: "steer", kind: "held", send: refused }],
  ];

  expect(slots.map(([name, slot]) => [name, takesTurn(slot)])).toEqual([
    ["Send", true],
    ["Aside", true],
    ["BTW", false],
    ["no message", false],
    ["refused Send", false],
  ]);
});

test("turns of one host time keep the host's tie order, and a Send's echo takes its place in it", () => {
  // The turns of the branch case in e2e/agent-view-history.e2e.ts: their ties order them neither
  // by id nor by the sequence the view first saw each at.
  const at = start + 50;
  const tied = (id: string, sequence: number, tie: string): TranscriptMessage => ({
    content: id,
    createdAt: new Date(at),
    id,
    role: "assistant",
    stream: { at, historyTie: `${tie.repeat(42)}A`, id, sequence },
  });
  const turns = [
    tied("turn-20", 110, "B"),
    tied("turn-21", 111, "b"),
    tied("turn-22", 112, "a"),
    tied("turn-24", 114, "A"),
  ];
  const message: KeyedMessage = { content: "Send", id: sendRowId("press"), role: "user" };
  const echo = { at, historyTie: `${"M".repeat(42)}A`, id: "echo of the Send", sequence: 113 };
  const local = new Map([[message.id, { message, stream: echo }]]);
  for (const order of permutations(turns)) {
    const context = order.map(({ id }) => id).join(", ");
    const placed = placeSendRows(null, order, new Map(), new Set(), true);
    expect(placed.messages.map(messageKey), context).toEqual([
      "turn-24",
      "turn-20",
      "turn-22",
      "turn-21",
    ]);
    const sent = placeSendRows(null, order, local, new Set(), true);
    expect(sent.messages.map(messageKey), context).toEqual([
      "turn-24",
      "turn-20",
      message.id,
      "turn-22",
      "turn-21",
    ]);
  }
});
