import { expect, test } from "bun:test";
import { Bench, copy, ID, page, read, receipt } from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import type { SessionItem, SessionRequest } from "../../test/native/session-judge/types";

const through = (n: number) =>
  new Map([[SESSION, { seq: BigInt(n), log_id: "log-1", log_seq: BigInt(n + 1) }]]);
const from = (n: number): SessionRequest => ({
  verb: "mail",
  request: { mailbox_id: "mailbox-1", after: new Map([[SESSION, BigInt(n)]]) },
});
const itemOf = (n: number): SessionItem => ({
  kind: "unreadable",
  messageId: ID(n),
  reason: { kind: "unreadable" },
});

function gives(b: Bench, n: number): void {
  b.judge.given(itemOf(n), b.seen);
  b.host = { ...b.host, handled: new Set([...b.host.handled, ID(n)]) };
  b.judge.said(ID(n), "done", false, b.now);
}

function confirms(b: Bench, n: number): void {
  b.answer(b.send(receipt(n)), {
    mailbox_id: b.store,
    log_id: "log-1",
    places: new Map([[SESSION, { seq: BigInt(n), log_seq: BigInt(n + 1), log_id: "log-1" }]]),
  });
}

for (const beforeDone of [false, true]) {
  test(`a higher live number ${beforeDone ? "before" : "after"} handling remains unconfirmed by the old place`, () => {
    const b = new Bench();
    b.signed();
    b.read([copy(1), copy(2)]);
    b.judge.given({ kind: "unreadable", messageId: ID(1), reason: { kind: "unreadable" } }, b.seen);
    if (beforeDone) b.judge.live(b.store, 3n, ID(1));
    b.host = { ...b.host, handled: new Set([ID(1)]) };
    b.judge.said(ID(1), "done", false, b.now);
    if (!beforeDone) b.judge.live(b.store, 3n, ID(1));
    b.answer(b.send(receipt(1)), {
      mailbox_id: b.store,
      log_id: "log-1",
      places: new Map([[SESSION, { seq: 1n, log_seq: 2n, log_id: "log-1" }]]),
    });
    b.answer(b.send(read), page([{ ...copy(3), message_id: ID(1) }]));
    b.judge.given({ kind: "unreadable", messageId: ID(1), reason: { kind: "unreadable" } }, b.seen);
    expect(b.judge.faults).toContain("3: a handled copy above the place is given again");
  });
}

const lower = "calls: a read names a lower number than the last copy that the library got";

test("the page of a read from the start sets the number, also where it is lower", () => {
  const b = new Bench();
  b.signed();
  b.answer(b.send(read), { ...page([copy(2)]), through: through(2) });
  const same = b.judge.copy();
  same.sent(b.call + 1, from(1), "same", b.seen);
  expect(same.faults).toContain(lower);
  b.answer(b.send(read), { ...page(), through: through(1) });
  b.send(from(1));
  expect(b.judge.faults).not.toContain(lower);
});

test("only the page of a read from the start lowers the number, and a live copy behind it raises it again", () => {
  const b = new Bench();
  b.signed();
  b.answer(b.send(read), { ...page(), through: through(1) });
  const anew = b.send(read);
  b.judge.liveCopy({ mailbox_id: "mailbox-1", copy: copy(2) }, true, b.seen);
  b.judge.given(itemOf(2), b.seen);
  b.answer(anew, { ...page(), through: through(1) });
  const falls = b.judge.copy();
  falls.sent(b.call + 1, from(1), "falls", b.seen);
  expect(falls.faults).not.toContain(lower);
  b.answer(b.send(from(1)), { ...page([copy(2)]), through: through(2) });
  b.answer(b.send(from(1)), { ...page(), through: through(1) });
  b.judge.sent(b.call + 1, from(1), "lower", b.seen);
  expect(b.judge.faults).toContain(lower);
});

test("a put-off message that comes again from memory raises no number, though a live copy of it came meanwhile", () => {
  for (const isPutOff of [true, false]) {
    const b = new Bench();
    b.signed();
    b.answer(b.send(read), { ...page([copy(2)]), through: through(2) });
    b.judge.given(itemOf(2), b.seen);
    if (isPutOff) b.judge.said(ID(2), "not-now", false, b.now);
    b.answer(b.send(read), { ...page(), through: through(1) });
    b.judge.live("mailbox-1", 2n, ID(2));
    b.now += 5_000;
    b.judge.given(itemOf(2), b.seen);
    b.send(from(1));
    expect(b.judge.faults.includes(lower)).toBe(!isPutOff);
  }
});

test("a number that a message was only heard under is forgotten once the place has passed it", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  gives(b, 1);
  b.judge.live(b.store, 3n, ID(9));
  b.read([copy(4)]);
  gives(b, 4);
  confirms(b, 4);
  b.read([{ ...copy(2), message_id: ID(9) }]);
  gives(b, 9);
  confirms(b, 2);
  b.judge.rests(b.seen);
  b.read([{ ...copy(2), message_id: ID(9) }]);
  gives(b, 9);
  expect(b.judge.faults).not.toContain("3: a handled copy above the place is given again");
});
