import { expect, test } from "bun:test";
import { hasEnded } from "../native/session";
import { copy, page, Rig, session } from "./native-session.test";
import { ack, currentReceipt, idle, messages } from "./native-session-cases.test";

test("EN1: close waits for two host calls and an unanswered receipt, and leaves the list", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
  rig.word("m1", "handled").event({ kind: "close", withinMs: 10_000 }).run();
  expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(0);
  rig.word("m2", "handled").word("m3", "handled");
  ack(rig);
  ack(rig);
  expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(1);
  expect(rig.calls("list")).toHaveLength(1);
  expect(hasEnded(rig.state, rig.now)).toBe(false);
  rig.event({ kind: "presence-ended" }).run();
  expect(hasEnded(rig.state, rig.now)).toBe(true);
});

test("EN2: a ready final receipt precedes presence end even inside a one-second bound", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
  const before = rig.acts.length;
  rig.event({ kind: "word", call: 1, word: "handled" });
  rig.event({ kind: "close", withinMs: 1000 }).run();
  const acts = rig.acts.slice(before);
  const receipt = acts.findIndex((act) => act.kind === "call" && act.request.verb === "receipt");
  const end = acts.findIndex((act) => act.kind === "end-presence");
  expect(receipt).toBeGreaterThanOrEqual(0);
  expect(end).toBeGreaterThan(receipt);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
  expect(hasEnded(rig.state, 1000)).toBe(true);
});

for (const forever of [false, true]) {
  test(`EN5: ${forever ? "end" : "close"} from inside give starts no later buffered copy`, () => {
    const rig = new Rig().start();
    const read = rig.last("mail");
    rig.event({
      kind: "answer",
      call: read.call,
      answer: {
        request_id: "read",
        result: page(Array.from({ length: 6 }, (_, n) => copy(n + 1))),
      },
    });
    while (rig.given().length === 0) rig.event({ kind: "time" });
    rig.event({ kind: forever ? "end" : "close", withinMs: 5000 }).word("m1", "handled");
    expect(messages(rig)).toEqual(["m1"]);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
  });
}

test("EN3: a late answer to any list-end try completes only this ending", () => {
  const rig = idle().event({ kind: "end", withinMs: 5000 }).run();
  const first = rig.last("list");
  rig.advance(250).advance(500);
  expect(rig.last("list").request).toEqual({
    verb: "list",
    request: { end: true, list_id: "list1" },
  });
  rig
    .event({
      kind: "answer",
      call: first.call,
      answer: { request_id: "first", result: { status: "ended" } },
    })
    .event({ kind: "presence-ended" })
    .run();
  expect(hasEnded(rig.state, rig.now)).toBe(true);
});
