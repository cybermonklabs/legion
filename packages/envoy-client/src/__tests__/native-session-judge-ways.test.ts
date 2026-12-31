import { expect, test } from "bun:test";
import { Bench, copy, page, read } from "../../test/native/session-judge/cases";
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

/** @internal A page has ended at 1, and the library has heard of 5. */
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
