import { expect, test } from "bun:test";
import { Bench, copy, ID, receipt } from "../../test/native/session-judge/cases";

const TWO_MINUTES = 120_000;
const untold = "silence: a receipt stands still for two minutes, and the host does not hear of it";
const unfounded =
  "silence: the host hears that its receipts stand still, and none has for two minutes";
const ofTheMail =
  "silence: the host hears of a standstill, and nothing has stood still for two minutes";
const never = "silence: the host never hears that its receipts have an answer again";

const HANDLED = {
  session: copy(1).session,
  seq: 1n,
  log_seq: 2n,
  log_id: "log-1",
  message_id: ID(1),
};

function confirms(): { readonly b: Bench; readonly call: number } {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  b.host = { ...b.host, handled: new Set([ID(1)]) };
  const call = b.send(receipt(1, HANDLED));
  b.judge.rests(b.seen);
  b.now += TWO_MINUTES;
  return { b, call };
}

test("a receipt without an answer for two minutes is told by its own word, and not as a standstill of the mail", () => {
  const { b } = confirms();
  b.judge.receiptsSilent(true, b.seen);
  b.judge.rests(b.seen);
  expect(b.judge.faults).toEqual([]);
  b.judge.silent(true, b.seen);
  expect(b.judge.faults).toEqual([ofTheMail]);
});

test("a receipt without an answer for two minutes is a fault where the host has not heard of it", () => {
  const { b } = confirms();
  b.judge.rests(b.seen);
  expect(b.judge.faults).toContain(untold);
});

test("the word on the receipts needs a receipt that has stood still for two minutes", () => {
  const { b } = confirms();
  b.now -= 1;
  b.judge.receiptsSilent(true, b.seen);
  expect(b.judge.faults).toEqual([unfounded]);
});

test("while the service calls the receipts malformed, the word needs a place that is not confirmed yet", () => {
  for (const [seq, faults] of [
    [2n, []],
    [1n, [unfounded]],
  ] as const) {
    const { b, call } = confirms();
    b.now -= TWO_MINUTES - 5_000;
    b.refuse(b.send(receipt(1, HANDLED)), "bad_request");
    const again = { ...copy(1), seq, log_seq: 3n, before: 1n };
    if (seq > 1n) b.judge.liveCopy({ mailbox_id: "mailbox-1", copy: again }, true, b.seen);
    b.answer(call, {
      mailbox_id: "mailbox-1",
      log_id: "log-1",
      places: new Map([[HANDLED.session, HANDLED]]),
    });
    b.judge.rests(b.seen);
    b.now += TWO_MINUTES;
    b.judge.receiptsSilent(true, b.seen);
    expect(b.judge.faults).toEqual([...faults]);
  }
});

test("once its receipt has an answer, the host has to hear that too", () => {
  const { b, call } = confirms();
  b.judge.receiptsSilent(true, b.seen);
  b.answer(call, {
    mailbox_id: "mailbox-1",
    log_id: "log-1",
    places: new Map([[HANDLED.session, HANDLED]]),
  });
  expect(b.judge.mailMissing(b.seen, 0)).toContain(never);
  b.judge.receiptsSilent(false, b.seen);
  expect(b.judge.mailMissing(b.seen, 0)).not.toContain(never);
});

test("a receipt that goes again on a new connection stands still only from then on", () => {
  const { b } = confirms();
  b.judge.disconnects(b.now);
  b.judge.connects(b.now);
  b.read([copy(1)]);
  b.judge.rests(b.seen);
  b.send(receipt(1, HANDLED));
  b.now += TWO_MINUTES - 1;
  b.judge.rests(b.seen);
  expect(b.judge.faults).not.toContain(untold);
  b.now += 1;
  b.judge.rests(b.seen);
  expect(b.judge.faults).toContain(untold);
});
