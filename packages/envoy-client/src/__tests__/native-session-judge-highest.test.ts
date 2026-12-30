import { expect, test } from "bun:test";
import { Bench, copy, ID, page, read, receipt } from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";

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
