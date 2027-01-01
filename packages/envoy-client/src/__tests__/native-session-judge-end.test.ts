import { expect, test } from "bun:test";
import {
  Bench,
  copy,
  ID,
  list,
  page,
  read,
  receipt,
  start,
} from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import type { SessionItem, SessionRequest } from "../../test/native/session-judge/types";

const early = "end: the end goes out before a receipt or a refusal that can still go";
const idle = "end: the end of the list waits for something else than a sign-in that is out";
const item: SessionItem = { kind: "unreadable", messageId: ID(1), reason: { kind: "unreadable" } };
const handled = { session: copy(1).session, seq: 1n, log_id: "log-1", log_seq: 2n };
const refuses: SessionRequest = {
  verb: "refuse",
  request: { mailbox_id: "mailbox-1", session: SESSION, seq: 1n, reason: { kind: "unreadable" } },
};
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

const place = { seq: 1n, log_id: "log-1", log_seq: 2n };
const confirms = (b: Bench, call: number) =>
  b.answer(call, {
    mailbox_id: "mailbox-1",
    log_id: "log-1",
    places: new Map([[copy(1).session, place]]),
  });

test("the end waits for no repeat of a receipt that an answer has confirmed, and for one that says more", () => {
  for (const [more, isEarly] of [
    [null, false],
    [{ ...handled, message_id: ID(1) }, true],
  ] as const) {
    const b = handlesOne();
    const first = b.send(receipt(1));
    b.now += 5_000;
    b.send(receipt(1, more));
    confirms(b, first);
    ends(b);
    b.send(end);
    expect(b.judge.faults.includes(early)).toBe(isEarly);
  }
});

const signIn = "end: the end goes out before the answer to a sign-in that is out";

test("the end waits for an older sign-in after try again to the newer one, and not after no_list", () => {
  for (const [code, isEarly] of [
    ["unavailable", true],
    ["no_list", false],
  ] as const) {
    const b = new Bench();
    b.signed();
    b.judge.connects(b.now);
    b.send(start);
    b.now += 5_000;
    const newer = b.send(start);
    ends(b);
    if (code === "unavailable") b.refuse(newer, code);
    else b.answer(newer, { status: "no_list", last_write: null });
    b.send(end);
    expect(b.judge.faults.includes(signIn)).toBe(isEarly);
  }
});

const newRights =
  "end: the end goes out before the answer to a list for new rights that a receipt waits for";
const listsFor: SessionRequest = {
  verb: "list",
  request: {
    start: false,
    base: { log_id: list.log_id, list_seq: list.list_seq, write: list.write },
    add: [],
    remove: [],
    saved: [],
    whole: false,
    new_session: false,
  },
};

function endsUnderNewRights(isConfirmed: boolean): { readonly b: Bench; readonly call: number } {
  const b = handlesOne();
  if (isConfirmed) confirms(b, b.send(receipt(1, { ...handled, message_id: ID(1) })));
  b.judge.newRights();
  b.judge.connects(b.now);
  const call = b.send(listsFor);
  ends(b);
  return { b, call };
}

test("the end waits for a list for new rights where a receipt waits for the first page, and not where none does", () => {
  for (const isConfirmed of [false, true]) {
    const { b } = endsUnderNewRights(isConfirmed);
    b.judge.rests(b.seen);
    expect(b.judge.faults.includes(idle)).toBe(isConfirmed);
    b.send(end);
    expect(b.judge.faults.includes(newRights)).toBe(!isConfirmed);
  }
});

test("the end goes with any other answer to that list than stored, and waits for the receipt after stored", () => {
  for (const [result, isOwed] of [
    [{ status: "stored", list, added: [], refused: [] }, true],
    [{ status: "no_list", last_write: null }, false],
    [{ status: "changed", context_id: "context", list }, false],
  ] as const) {
    const { b, call } = endsUnderNewRights(false);
    b.answer(call, result);
    b.judge.rests(b.seen);
    expect(b.judge.faults.includes(idle)).toBe(!isOwed);
    b.send(end);
    expect(b.judge.faults.includes(newRights)).toBe(false);
    expect(b.judge.faults.includes(early)).toBe(isOwed);
  }
});

test("the end waits for a receipt whose named wait is over before the bound, and for no longer one", () => {
  for (const [wait, isEarly] of [
    [2_000, true],
    [20_000, false],
  ] as const) {
    const b = handlesOne();
    b.refuse(b.send(receipt(1)), "unavailable", wait);
    ends(b);
    const waits = new Bench();
    Object.assign(waits, { ...b, judge: b.judge.copy(), requests: new Map(b.requests) });
    waits.judge.rests(waits.seen);
    expect(waits.judge.faults.includes(idle)).toBe(!isEarly);
    b.send(end);
    expect(b.judge.faults.includes(early)).toBe(isEarly);
  }
});

test("the end waits on a new connection for the receipt of an empty page, and not once it was answered", () => {
  for (const isAnswered of [false, true]) {
    const b = new Bench();
    b.signed();
    b.read([]);
    const call = b.send(receipt(0));
    if (isAnswered) b.answer(call, { mailbox_id: "mailbox-1", log_id: "log-1", places: new Map() });
    b.judge.connects(b.now);
    b.send(read);
    ends(b);
    b.judge.rests(b.seen);
    expect(b.judge.faults.includes(idle)).toBe(isAnswered);
  }
});

test("the end waits for a receipt called malformed whatever the pause of a try without use, and for no longer named wait", () => {
  const isOfNoUse = { code: "other_mailbox", mailbox_id: "mailbox-1" };
  const isMalformed = { code: "bad_request" };
  const names = { code: "unavailable", retry_after_ms: 60_000 };
  for (const [older, newer, isIdle] of [
    [isOfNoUse, isMalformed, false],
    [isOfNoUse, isOfNoUse, true],
    [names, isMalformed, true],
  ] as const) {
    const b = handlesOne();
    for (const refusal of [older, newer]) {
      const call = b.send(receipt(1));
      const request_id = call.toString(16).padStart(32, "0");
      b.judge.answered(call, { request_id, refusal }, receipt(1), [], b.seen);
      b.now += 2_000;
    }
    b.judge.ends(b.now, b.now + 1_000);
    b.judge.rests(b.seen);
    expect(b.judge.faults.includes(idle)).toBe(isIdle);
  }
});

test("the end waits for a refusal of a copy that the host was never given, where its named wait ends before the bound", () => {
  for (const [wait, isEarly] of [
    [1_000, true],
    [20_000, false],
  ] as const) {
    const b = new Bench();
    b.signed();
    b.read([]);
    b.copies = [copy(1)];
    b.judge.live("mailbox-1", 1n, ID(1));
    b.host = { ...b.host, refused: new Set([ID(1)]) };
    b.refuse(b.send(refuses), "unavailable", wait);
    ends(b);
    b.send(end);
    expect(b.judge.faults.includes(early)).toBe(isEarly);
  }
});

test("the end waits for a new place only where the named wait of the receipt ends before the bound", () => {
  for (const [wait, isIdle] of [
    [2_000, false],
    [60_000, true],
  ] as const) {
    const b = handlesOne();
    b.refuse(b.send(receipt(1, { ...handled, message_id: ID(1) })), "unavailable", wait);
    b.read([copy(1), copy(2)]);
    b.judge.given({ ...item, messageId: ID(2) }, b.seen);
    b.judge.said(ID(2), "done", false, b.now);
    b.host = { ...b.host, handled: new Set([ID(1), ID(2)]) };
    ends(b);
    b.judge.rests(b.seen);
    expect(b.judge.faults.includes(idle)).toBe(isIdle);
  }
});

test("the end waits for the repeat of a receipt whose place a page from the start has shown lower, whatever mailbox was the present one", () => {
  for (const comes of ["first", "after a newer try", "after an older try"])
    for (const isLower of [true, false]) {
      const b = handlesOne();
      const sent = b.send(receipt(1, { ...handled, message_id: ID(1) }));
      const through = new Map([[SESSION, place]]);
      const shows = { ...page(isLower ? [copy(1)] : []), through };
      goesOn(b);
      if (comes !== "first") {
        const tries = [b.send(read), b.send(read)];
        if (comes === "after a newer try") tries.reverse();
        const [other = 0, own = 0] = tries;
        b.answer(other, page([], "mailbox-2"));
        b.answer(own, shows);
      }
      b.store = "mailbox-1";
      b.judge.live("mailbox-1", 1n, ID(1));
      b.answer(b.send(read), comes === "first" ? shows : { ...page(), through });
      confirms(b, sent);
      b.judge.connects(b.now);
      b.send(read);
      ends(b);
      b.judge.rests(b.seen);
      expect([comes, isLower, b.judge.faults.includes(idle)]).toEqual([comes, isLower, !isLower]);
    }
});
