import { describe, expect, test } from "bun:test";
import { gapIdOf } from "../../test/native/hex-id";
import {
  A,
  after,
  handles,
  mailOf,
  pageOf,
  placesOf,
  takesReceipt,
} from "../../test/native/replaced-bench";
import {
  ack,
  copy,
  currentReceipt,
  gap,
  giveGap,
  known,
  messages,
  page,
  Rig,
  reconnect,
  session,
} from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

const copies = [copy(1), copy(2), copy(3), copy(4)];
const started = (): Rig => new Rig().start().answer("mail", page(copies));
const at = (seq: number) =>
  seq === 0
    ? new Map()
    : new Map([[session, { seq: BigInt(seq), log_seq: BigInt(seq * 10), log_id: "l1" }]]);
const say = (rig: Rig, seq: number): Rig =>
  rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places: at(seq) });
const refuse = (rig: Rig, refusal: object): Rig =>
  rig
    .event({
      kind: "answer",
      call: rig.last("receipt").call,
      answer: { request_id: "x", refusal } as never,
    })
    .run();
const finish = (rig: Rig, ...numbers: readonly number[]): Rig => {
  for (const number of numbers) rig.word(`m${number}`, "handled");
  return rig;
};
const sent = (rig: Rig) => rig.calls("receipt").length;
const placed = (rig: Rig): number => Number(currentReceipt(rig).places.get(session)?.seq ?? 0n);

function expectAfter(rig: Rig, ms: number, nth: number, place: number): void {
  const from = rig.now;
  rig.advance(from + ms - 1);
  expect(sent(rig)).toBe(nth - 1);
  rig.advance(from + ms);
  expect([sent(rig), placed(rig)]).toEqual([nth, place]);
}

describe("HB12: a place that no receipt has named yet goes at once, and one that goes again waits", () => {
  test("the place that was sent is confirmed, and the newer one goes at once", () => {
    const rig = finish(started(), 1, 2, 3, 4);
    expect([sent(rig), placed(rig)]).toEqual([1, 1]);
    say(rig, 1);
    expect([sent(rig), placed(rig)]).toEqual([2, 4]);
  });

  test("it goes at once during the pause of a repeated place, and the pauses then begin anew", () => {
    const rig = say(finish(started(), 1), 0);
    expectAfter(rig, 5_000, 2, 1);
    say(rig, 0);
    rig.advance(rig.now + 1_000);
    expect(sent(rig)).toBe(2);
    finish(rig, 2);
    expect([sent(rig), placed(rig)]).toEqual([3, 2]);
    say(rig, 0);
    expectAfter(rig, 5_000, 4, 2);
    say(rig, 0);
    expectAfter(rig, 10_000, 5, 2);
  });

  test("so does the place behind a refused message, which brings no newer handled message", () => {
    const rig = say(finish(started(), 1), 0);
    rig.word("m2", "never").answer("refuse", { status: "refused" });
    expect([sent(rig), placed(rig)]).toEqual([2, 2]);
    expect(currentReceipt(rig).handled).toBeNull();
  });

  test("so it does when the host was faster than the low answer, and the pauses begin with that place", () => {
    const rig = say(finish(started(), 1, 2, 3), 0);
    expect([sent(rig), placed(rig)]).toEqual([2, 3]);
    say(rig, 0);
    expectAfter(rig, 5_000, 3, 3);
  });

  test("a higher answered place brings no receipt", () => {
    const rig = say(finish(started(), 1), 3);
    rig.advance(60_000);
    expect(sent(rig)).toBe(1);
  });

  test("nor does it finish a copy that the host has put off: it comes again, and the own place stays before it", () => {
    const rig = finish(new Rig().start().answer("mail", page(copies.slice(0, 3))), 1);
    rig.word("m2", "not-now");
    say(finish(rig, 3), 3);
    expect([sent(rig), placed(rig)]).toEqual([2, 1]);
    rig.advance(rig.now + 5_000);
    expect(messages(rig)).toEqual(["m1", "m2", "m3", "m2"]);
  });

  test("nor copies of a page that wait for a free call", () => {
    const rig = finish(new Rig(2).start().answer("mail", page(copies)), 1);
    say(rig, 4);
    expect(messages(rig)).toEqual(["m1", "m2", "m3"]);
    finish(rig, 3);
    expect([sent(rig), placed(rig)]).toEqual([2, 1]);
    expect(messages(rig)).toEqual(["m1", "m2", "m3", "m4"]);
  });

  test("nor a live copy that was dropped: the next read brings it, with the one that is missing before it", () => {
    const rig = finish(new Rig().start().answer("mail", page([copy(1)])), 1);
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(3) } }).run();
    say(rig, 3).answer("mail", page([copy(2), copy(3)]));
    expect(messages(rig)).toEqual(["m1", "m2", "m3"]);
    finish(rig, 3);
    expect([sent(rig), placed(rig)]).toEqual([2, 1]);
  });

  test("it hides no message that the host has handled since: one receipt goes that names it", () => {
    const rig = say(finish(started(), 1, 2, 3), 4);
    expect([sent(rig), currentReceipt(rig).handled?.message_id]).toEqual([2, "m3"]);
    say(rig, 4);
    rig.advance(rig.now + 60_000);
    expect(sent(rig)).toBe(2);
  });

  test("a gap that the host has saved goes at once during such a pause, and so does a newer handled message", () => {
    const rig = new Rig().start().answer("mail", page(copies, 4n, { gaps: [gap()] }));
    say(finish(rig, 1), 0);
    expect(sent(rig)).toBe(1);
    giveGap(rig, "handled");
    expect(sent(rig)).toBe(2);
    expect(currentReceipt(rig)).toEqual(
      expect.objectContaining({ places: at(1), gaps: [gapIdOf(gap())] })
    );
    say(rig, 0);
    finish(rig, 3);
    expect(sent(rig)).toBe(3);
    expect(currentReceipt(rig)).toMatchObject({ handled: { message_id: "m3" }, gaps: [] });
    say(rig, 0);
    expectAfter(rig, 20_000, 4, 1);
  });

  for (const isOut of [false, true])
    test(`a gap that a page names again ${isOut ? "while its receipt is out" : "after its receipt"} waits for the end of such a pause, and a new gap beside it does not`, () => {
      const rig = new Rig().start().answer("mail", page([copy(1)], 1n, { gaps: [gap()] }));
      const show = (seq: number, ...gaps: ReturnType<typeof gap>[]): void => {
        const mail = known(BigInt(seq));
        rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
        rig.answer("mail", page([copy(seq)], BigInt(seq), { gaps }));
      };
      say(finish(rig, 1), 0);
      giveGap(rig, "handled");
      expect([sent(rig), currentReceipt(rig).gaps]).toEqual([2, [gapIdOf(gap())]]);
      if (isOut) show(2, gap());
      say(rig, 0);
      if (!isOut) show(2, gap());
      expect(sent(rig)).toBe(2);
      show(3, gap(), gap(20));
      expect(sent(rig)).toBe(2);
      giveGap(rig, "handled");
      expect(sent(rig)).toBe(3);
      expect(currentReceipt(rig).gaps).toEqual([gapIdOf(gap()), gapIdOf(gap(20))]);
      say(rig, 0);
      show(4, gap());
      expectAfter(rig, 20_000, 4, 1);
      expect(currentReceipt(rig).gaps).toEqual([gapIdOf(gap())]);
    });

  test("a receipt without an answer holds the newer place back, also after an answer that cannot be read", () => {
    const silent = finish(started(), 1);
    finish(silent, 2);
    expectAfter(silent, 5_000, 2, 2);

    const rig = finish(started(), 1);
    rig.event({ kind: "malformed", call: rig.last("receipt").call }).run();
    finish(rig, 2);
    expectAfter(rig, 5_000, 2, 2);
  });

  test("a wait that the service names holds each receipt back", () => {
    const rig = finish(started(), 1);
    refuse(rig, { code: "unavailable", retry_after_ms: 8_000 });
    finish(rig, 2);
    expectAfter(rig, 8_000, 2, 2);
  });

  test("a place whose receipt was lost with the connection goes at once after an answer to a receipt that did not name it", () => {
    const rig = finish(started(), 1, 2);
    ack(rig);
    expect([sent(rig), placed(rig)]).toEqual([2, 2]);
    reconnect(rig).answer("mail", page([copy(1, { message_id: "x" }), copy(2), copy(3)]));
    expect(sent(rig)).toBe(3);
    expect(currentReceipt(rig)).toEqual(
      expect.objectContaining({
        places: at(0),
        handled: expect.objectContaining({ message_id: "m2" }),
      })
    );
    say(rig, 0).word("x", "handled");
    expect([sent(rig), placed(rig)]).toEqual([4, 2]);
  });

  test("a wait that the service names goes on over a new connection, also for such a place", () => {
    const rig = finish(started(), 1);
    refuse(rig, { code: "unavailable", retry_after_ms: 8_000 });
    reconnect(finish(rig, 2)).answer("mail", page(copies));
    expectAfter(rig, 8_000, 2, 2);
  });

  test("the pause after other_mailbox goes on too: a new connection lets one receipt go, and the next one waits", () => {
    const other = { code: "other_mailbox", mailbox_id: "m2" };
    const rig = refuse(finish(started(), 1), other).answer("mail", page(copies));
    expect(sent(rig)).toBe(1);
    reconnect(rig).answer("mail", page(copies));
    expect([sent(rig), placed(rig)]).toEqual([2, 1]);
    refuse(rig, other).answer("mail", page(copies));
    expectAfter(finish(rig, 2), 10_000, 3, 2);
  });
});

test("HB12: a confirmed place that the answer about another mailbox shows lower goes again with growing pauses", () => {
  const rig = after({ [A]: { status: "taken" } });
  const own = [mailOf(session, 1), mailOf(session, 2)];
  rig.answer("mail", pageOf({ [A]: 1, [session]: 2 }, [mailOf(A, 1), ...own]));
  handles(rig, "own1", "own2");
  while (rig.state.attempts.some(({ kind }) => kind === "receipt")) takesReceipt(rig);
  expect(rig.state.mailbox.answered?.seq).toBe(2n);
  handles(rig, "A1");
  const before = sent(rig);
  const places = new Map([...currentReceipt(rig).places, ...at(1)]);
  const lower = () => rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places });
  lower();
  for (const [nth, ms] of [5_000, 10_000].entries()) {
    const from = rig.now;
    rig.advance(from + ms - 1);
    expect(sent(rig)).toBe(before + nth);
    rig.advance(from + ms);
    expect(sent(rig)).toBe(before + nth + 1);
    expect(placesOf(rig)).toEqual({ A: 1, own: 2 });
    lower();
  }
});
