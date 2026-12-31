import { expect, test } from "bun:test";
import { Bench, copy, list, NOW, page, read, receipt } from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import type { SessionRequest } from "../../test/native/session-judge/types";

const OTHER = "mailbox-2";
const refuse: SessionRequest = {
  verb: "refuse",
  request: {
    mailbox_id: "mailbox-1",
    session: SESSION,
    seq: 1n,
    reason: { kind: "host_refused" },
  },
};
const HELD = "calls: after_bad_request (refuse)";

function signed(): Bench {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  return b;
}

function live(b: Bench, store: string): void {
  b.judge.live(store, 1n, undefined);
}

/** @internal A page names this mailbox, and another one was the present one before. */
function leads(b: Bench, store: string): void {
  b.now += 5_000;
  b.answer(b.send(read), page([copy(1)], store));
}

test("bad_request to an older try counts for nothing for good, and that to the newest one stops the calls", () => {
  const next: SessionRequest = {
    verb: "mail",
    request: { mailbox_id: "mailbox-1", after: new Map([[SESSION, 1n]]), reach: 5n },
  };
  for (const isNewest of [false, true]) {
    const b = signed();
    b.judge.live("mailbox-1", 5n, undefined);
    const older = b.send(next);
    b.now += 5_000;
    const newer = b.send(next);
    b.refuse(newer, "unavailable", 1_000);
    b.refuse(isNewest ? newer : older, "bad_request");
    expect(b.judge.isUnfit("mail")).toBe(false);
    b.now += 5_000;
    const last = b.send(next);
    if (isNewest) b.refuse(last, "bad_request");
    expect(b.judge.isUnfit("mail")).toBe(isNewest);
  }
});

test("a page of another mailbox than the present one allows one more try of a refusal called malformed", () => {
  const b = signed();
  b.refuse(b.send(refuse), "bad_request");
  live(b, OTHER);
  leads(b, "mailbox-1");
  b.refuse(b.send(refuse), "bad_request");
  expect(b.judge.faults).not.toContain(HELD);
  b.now += 60_000;
  b.send(refuse);
  expect(b.judge.faults).toContain(HELD);
});

test("without such a page no refusal called malformed goes again, whatever names another mailbox", () => {
  for (const names of [
    () => {},
    (b: Bench) => live(b, OTHER),
    (b: Bench) => {
      live(b, OTHER);
      leads(b, OTHER);
    },
  ]) {
    const b = signed();
    b.refuse(b.send(refuse), "bad_request");
    names(b);
    b.now += 60_000;
    b.send(refuse);
    expect(b.judge.faults).toContain(HELD);
  }
});

test("a receipt names the finished place that is owed, and may leave out one below the answered place", () => {
  const LEFT_OUT = "receipts: a receipt leaves out a finished place";
  for (const isAnswered of [false, true]) {
    const b = signed();
    b.host = { ...b.host, handled: new Set([copy(1).message_id]) };
    if (isAnswered)
      b.answer(b.send(receipt(1)), {
        mailbox_id: "mailbox-1",
        log_id: "log-1",
        places: new Map([[SESSION, { seq: 1n, log_id: "log-1", log_seq: 2n }]]),
      });
    b.send(receipt());
    if (isAnswered) expect(b.judge.faults).not.toContain(LEFT_OUT);
    else expect(b.judge.faults).toContain(LEFT_OUT);
  }
});

test("a list that only a change of a topic waits for is no standstill of the mail", () => {
  const change: SessionRequest = {
    verb: "list",
    request: {
      start: false,
      base: { log_id: "log-1", list_seq: 1n, write: list.write },
      add: ["T"],
      remove: [],
      saved: [],
      whole: false,
      new_session: false,
    },
  };
  const untold =
    "silence: the host hears of a standstill, and nothing has stood still for two minutes";
  for (const isLate of [true, false]) {
    const b = signed();
    const asks = () =>
      b.judge.liveCopy(
        { mailbox_id: "mailbox-1", copy: { ...copy(2), log_id: "log-2" } },
        true,
        b.seen
      );
    b.send(change);
    if (!isLate) asks();
    b.judge.rests(b.seen);
    b.now = NOW + 120_000;
    if (isLate) asks();
    b.judge.silent(true, b.seen);
    if (isLate) expect(b.judge.faults).toContain(untold);
    else expect(b.judge.faults).not.toContain(untold);
  }
});
