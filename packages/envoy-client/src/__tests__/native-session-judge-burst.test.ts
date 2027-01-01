import { expect, test } from "bun:test";
import { hexId } from "../../test/native/hex-id";
import { STORED } from "../../test/native/session-bench";
import { Bench, list, page, read } from "../../test/native/session-judge/cases";
import type { SessionRequest } from "../../test/native/session-judge/types";

const round = "calls: lists go round without a pause";

const lists = (change: { readonly add?: string[]; readonly saved?: string[] } = {}) =>
  ({
    verb: "list",
    request: {
      start: false,
      base: { log_id: list.log_id, list_seq: list.list_seq, write: list.write },
      add: [],
      remove: [],
      saved: [],
      whole: false,
      new_session: false,
      ...change,
    },
  }) satisfies SessionRequest;

function begun(): Bench {
  const b = new Bench();
  b.signed();
  b.read([]);
  return b;
}

function goes(b: Bench, nth: number, request: SessionRequest = lists({ saved: ["T"] })): void {
  const named = { ...list, list_seq: BigInt(nth + 2), write: hexId("list", nth + 2) };
  b.answer(b.send(request), { ...STORED, list: named });
}

test("more than eight lists in one instant because of the answers alone are a round", () => {
  const b = begun();
  for (let nth = 0; nth < 8; nth += 1) goes(b, nth);
  expect(b.judge.faults).not.toContain(round);
  goes(b, 8);
  expect(b.judge.faults).toContain(round);
});

test("lists that wait in between, or that a heartbeat, a read or a new wish brings, are none", () => {
  const between: readonly ((b: Bench, nth: number) => SessionRequest | undefined)[] = [
    (b) => {
      b.now += 1;
      return undefined;
    },
    (b) => {
      b.judge.connects(b.now);
      return undefined;
    },
    (b) => {
      b.answer(b.send(read), page());
      return undefined;
    },
    (_, nth) => lists({ add: [`T${nth}`] }),
  ];
  for (const comes of between) {
    const b = begun();
    for (let nth = 0; nth < 12; nth += 1) goes(b, nth, comes(b, nth));
    expect(b.judge.faults).not.toContain(round);
  }
});

test("the parts of a list that was too long are none, and a round of too long ones is", () => {
  const topics = Array.from({ length: 12 }, (_, n) => `T${n}`);
  const b = begun();
  b.refuse(b.send(lists({ add: topics })), "list_too_large");
  for (const [nth, topic] of topics.entries()) goes(b, nth, lists({ add: [topic] }));
  expect(b.judge.faults).not.toContain(round);
  for (let nth = 0; nth < 9; nth += 1) goes(b, nth, lists({ add: topics }));
  expect(b.judge.faults).toContain(round);
});
