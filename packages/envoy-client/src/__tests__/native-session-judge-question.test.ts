import { expect, test } from "bun:test";
import { Bench, list, start } from "../../test/native/session-judge/cases";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const missing = "follows: an owed sign-in waits for an unrelated save";

test("the owed sign-in waits for the host's unanswered whole-list question", () => {
  const b = new Bench();
  b.judge.connects();
  b.host = { ...b.host, isAsked: true, topics: ["T"] };
  b.answer(b.send(start), { status: "changed", list });
  b.judge.asked();
  b.judge.rests(b.seen);
  expect(b.judge.faults).not.toContain(missing);
  b.judge.named(b.host);
  b.judge.rests(b.seen);
  expect(b.judge.faults).toContain(missing);
});

test("a whole-list question beside an older whole call eventually heals", () => {
  expect(faultsOfOrder("an ask for the list beside a whole one", "all is healed")).toEqual([]);
});

test("a failed whole-list callback remains an open question while its retry waits", () => {
  expect(
    faultsOfOrder("an ask for the list beside a whole one", "the host cannot name its list")
  ).toEqual([]);
});
