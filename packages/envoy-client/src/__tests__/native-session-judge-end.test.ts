import { expect, test } from "bun:test";
import { Bench, copy, ID, read, receipt } from "../../test/native/session-judge/cases";
import type { SessionItem, SessionRequest } from "../../test/native/session-judge/types";

const early = "end: the end goes out before a receipt or a refusal that can still go";
const idle = "end: the end of the list waits for something else than a sign-in that is out";
const item: SessionItem = { kind: "unreadable", messageId: ID(1), reason: { kind: "unreadable" } };
const handled = { session: copy(1).session, seq: 1n, log_id: "log-1", log_seq: 2n };
const end: SessionRequest = { verb: "list", request: { end: true, list_id: "list-1" } };

function handlesOne(): Bench {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  b.judge.given(item, b.seen);
  b.judge.said(ID(1), "done", false, b.now);
  b.host = { ...b.host, handled: new Set([ID(1)]) };
  return b;
}

function goesOn(b: Bench): void {
  b.store = "mailbox-2";
  b.judge.live("mailbox-2", 1n, ID(9));
}

const ends = (b: Bench) => b.judge.ends(b.now, b.now + 10_000);

test("the end waits for a receipt of the present mailbox, and for none of a mailbox that is gone", () => {
  const b = handlesOne();
  b.send(receipt(1, { ...handled, message_id: ID(1) }));
  b.refuse(b.send(read), "no_list");
  const gone = b.judge.copy();
  ends(b);
  b.send(end);
  expect(b.judge.faults).toContain(early);
  const other = new Bench();
  Object.assign(other, { ...b, judge: gone });
  goesOn(other);
  ends(other);
  other.send(end);
  expect(other.judge.faults).not.toContain(early);
});

test("the end may wait until a receipt has named what was handled in the mailbox before", () => {
  const b = handlesOne();
  b.answer(b.send(receipt(1)), {
    mailbox_id: "mailbox-1",
    log_id: "log-1",
    places: new Map([[copy(1).session, { seq: 1n, log_id: "log-1", log_seq: 2n }]]),
  });
  goesOn(b);
  b.read([]);
  ends(b);
  b.judge.rests(b.seen);
  expect(b.judge.faults).not.toContain(idle);
  b.answer(b.send(receipt(0, { ...handled, message_id: ID(1) }, "mailbox-2")), {
    mailbox_id: "mailbox-2",
    log_id: "log-1",
    places: new Map(),
  });
  b.judge.rests(b.seen);
  expect(b.judge.faults).toContain(idle);
});
