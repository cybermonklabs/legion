import { expect, test } from "bun:test";

import { dispatchMetadata, type KeyedMessage, messageKey, sendRowId } from "./dispatch-marks";
import { placeSendRows, type TranscriptMessage } from "./use-send-rows";

function* permutations<T>(items: readonly T[]): Generator<T[]> {
  if (items.length === 0) yield [];
  for (const [index, item] of items.entries()) {
    for (const rest of permutations(items.filter((_, i) => i !== index))) {
      yield [item, ...rest];
    }
  }
}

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

test("a Send preserves every surviving row's side through all 720 arrival orders", () => {
  const events = ["stored read", "replay", "POST", "echo", "answer", "MID"] as const;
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
  const middle = streamed("MID", 40, 4);
  const echo = { at: start + 50, id: "echo of the Send", sequence: 5 };
  const answer = streamed("answer to the Send", 50, 6, "assistant");

  let orders = 0;
  for (const order of permutations(events)) {
    orders++;
    const arrived = new Set<(typeof events)[number]>();
    const replayedIds = new Set<string>();
    let previous = placeSendRows(null, [beforePress], new Map(), replayedIds, false);
    let previousSides = new Map<string, boolean>();
    for (const event of ["press", ...order] as const) {
      if (event !== "press") arrived.add(event);
      if (event === "replay") {
        for (const row of [beforePress, lateReplay, storedEcho]) replayedIds.add(row.id);
        if (arrived.has("MID")) replayedIds.add(middle.id);
        if (arrived.has("answer")) replayedIds.add(answer.id);
      }

      const read = arrived.has("stored read");
      const replay = arrived.has("replay");
      const knownTime = read || arrived.has("POST") ? storedAt : undefined;
      const stream = arrived.has("echo") ? echo : undefined;
      const candidates = [beforePress];
      if (read) candidates.push(replay ? storedEcho : lateStored);
      if (replay) candidates.push(lateReplay);
      if (arrived.has("MID")) candidates.push(middle);
      if (arrived.has("answer")) candidates.push(answer);
      const message =
        knownTime === undefined ? pressed : { ...pressed, createdAt: new Date(knownTime) };
      const local = new Map([[pressed.id, { message, storedAt: knownTime, stream }]]);
      previous = placeSendRows(previous, candidates, local, replayedIds, read && replay);

      const context = `${order.join(" → ")}; after ${event}`;
      expect(
        previous.messages.filter(({ id }) => id === pressed.id),
        context
      ).toHaveLength(1);
      const keys = previous.messages.map(messageKey);
      const sendIndex = keys.indexOf(pressed.id);
      const sides = new Map(keys.map((key, index) => [key, index < sendIndex]));
      sides.delete(pressed.id);
      expect(sides.size, context).toBe(candidates.length);
      for (const candidate of candidates) {
        expect(sides.has(messageKey(candidate)), context).toBe(true);
      }
      for (const [key, above] of previousSides) {
        if (sides.has(key)) expect(sides.get(key), `${context}: ${key}`).toBe(above);
      }
      expect(sides.get(beforePress.id), context).toBe(true);
      if (read) expect(sides.get(lateStored.id), context).toBe(true);
      if (replay) expect(sides.get(lateReplay.id), context).toBe(true);
      if (arrived.has("answer")) expect(sides.get(answer.id), context).toBe(false);
      if (event === "MID") expect(sides.get(middle.id), context).toBe(stream !== undefined);
      previousSides = sides;
    }
  }
  expect(orders).toBe(720);
});
