import { expect, test } from "bun:test";
import { Bench, copy, ID, page, read, receipt } from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import { NOTHING } from "../../test/native/session-judge/nothing";
import type { SessionRequest } from "../../test/native/session-judge/types";
import { Sides } from "../../test/native/session-judge/ways";

const OTHER = "mailbox-2";
const PAUSE = "calls: a call that has heard of another mailbox goes again before its pause (mail)";
const FIRST = "calls: the first read of a connection does not go at once";
const named = (after = 1n): SessionRequest => ({
  verb: "mail",
  request: { mailbox_id: "mailbox-1", after: new Map([[SESSION, after]]), reach: 5n },
});

class Splits extends Sides {
  split(): void {
    this.parts((facts) => [
      { ...facts, causes: facts.causes * 2 },
      { ...facts, causes: facts.causes * 2 + 1 },
    ]);
  }

  join(): void {
    this.turns((facts) => ({ ...facts, causes: 0 }));
  }
}

test("the judge follows sixteen ways and says so when there are more", () => {
  const sides = new Splits([NOTHING]);
  for (let n = 0; n < 4; n += 1) sides.split();
  sides.join();
  for (let n = 0; n < 4; n += 1) sides.split();
  expect(sides.faults).toEqual([]);
  sides.split();
  expect(sides.faults).toEqual(["judge: more than 16 ways stay open side by side"]);
});

function behind(): Bench {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  b.judge.live("mailbox-1", 5n, undefined);
  return b;
}

test("a page of another mailbox than its read names counts like no answer", () => {
  const b = behind();
  b.answer(b.send(named()), page([], OTHER));
  b.send(named());
  expect(b.judge.faults).toContain("calls: one_at_a_time (mail)");
});

test("another mailbox lets the reads that name one wait, and the first read of a connection goes without a name", () => {
  const again = (request: SessionRequest | undefined) => {
    const b = behind();
    const call = b.send(named());
    b.judge.answered(
      call,
      {
        request_id: call.toString(16).padStart(32, "0"),
        refusal: { code: "other_mailbox", mailbox_id: OTHER },
      },
      named(),
      [],
      b.seen
    );
    b.answer(b.send(read), page([copy(1)]));
    b.judge.connects(b.now);
    if (request !== undefined) b.send(request);
    b.judge.rests(b.seen);
    return b.judge.faults;
  };
  expect(again(read)).toEqual([]);
  expect(again(named())).toContain(PAUSE);
  expect(again(undefined)).toContain(FIRST);
});

test("`other_mailbox` to a receipt without a newer answer may count for nothing after two minutes too", () => {
  const unasked = "calls: no read of another mailbox goes at once";
  for (const age of [119_999, 120_000]) {
    const b = behind();
    b.answer(b.send(named()), page([copy(5)]));
    b.host = { ...b.host, handled: new Set([ID(1), ID(5)]) };
    const first = b.send(receipt(5));
    b.now += age;
    b.judge.answered(
      first,
      {
        request_id: first.toString(16).padStart(32, "0"),
        refusal: { code: "other_mailbox", mailbox_id: OTHER },
      },
      receipt(5),
      [],
      b.seen
    );
    b.judge.rests(b.seen);
    expect(b.judge.faults.includes(unasked)).toBe(age < 120_000);
  }
});

test("`other_mailbox` to an older try of a receipt asks for a read for two minutes, and may count for nothing then", () => {
  const unasked = "calls: no read of another mailbox goes at once";
  for (const age of [119_999, 120_000]) {
    const b = behind();
    b.answer(b.send(named()), page([copy(5)]));
    b.host = { ...b.host, handled: new Set([ID(1), ID(5)]) };
    const start = b.now;
    const first = b.send(receipt(5));
    b.now += 6_250;
    b.answer(b.send(receipt(5)), {
      mailbox_id: "mailbox-1",
      log_id: "log-1",
      places: new Map([[SESSION, { seq: 5n, log_id: "log-1", log_seq: 6n }]]),
    });
    b.now = start + age;
    b.judge.answered(
      first,
      {
        request_id: first.toString(16).padStart(32, "0"),
        refusal: { code: "other_mailbox", mailbox_id: OTHER },
      },
      receipt(5),
      [],
      b.seen
    );
    b.judge.rests(b.seen);
    expect(b.judge.faults).toEqual(age < 120_000 ? [unasked] : []);
  }
});
