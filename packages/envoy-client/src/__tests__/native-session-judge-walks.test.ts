import { expect, test } from "bun:test";
import {
  Bench,
  copy,
  ID,
  list,
  liveFrame,
  page,
  read,
  receipt,
  start,
} from "../../test/native/session-judge/cases";
import { confirmingAfter, confirmingFaults } from "../../test/native/session-judge/confirming";
import { SESSION } from "../../test/native/session-judge/context";
import { deliveryFacts } from "../../test/native/session-judge/delivery";
import { fullPageFacts } from "../../test/native/session-judge/full-page";
import { EMPTY_HOST } from "../../test/native/session-judge/host";
import { NOTHING } from "../../test/native/session-judge/nothing";
import type { SessionItem, SessionRequest } from "../../test/native/session-judge/types";

const early = "end: the end goes out before a receipt or a refusal that can still go";
const idle = "end: the end of the list waits for something else than a sign-in that is out";
const unsaid = "end: the end goes out, and a receipt or a refusal that can go has never gone out";
const item: SessionItem = { kind: "unreadable", messageId: ID(1), reason: { kind: "unreadable" } };
const end: SessionRequest = { verb: "list", request: { end: true, list_id: "list-1" } };
const refuse = (seq: bigint): SessionRequest => ({
  verb: "refuse",
  request: { mailbox_id: "mailbox-1", session: SESSION, seq, reason: { kind: "host_refused" } },
});
const through = (seq: bigint) => new Map([[SESSION, { seq, log_id: "log-1", log_seq: seq + 1n }]]);
const ends = (b: Bench, withinMs = 10_000) => b.judge.ends(b.now, b.now + withinMs);

function rests(b: Bench): readonly string[] {
  b.judge.rests(b.seen);
  return b.judge.faults;
}

function reads(copies = [copy(1)]): Bench {
  const b = new Bench();
  b.signed();
  b.read(copies);
  return b;
}

function handlesOne(): Bench {
  const b = reads();
  b.judge.said(ID(1), "done", false, b.now);
  b.host = { ...b.host, handled: new Set([ID(1)]) };
  return b;
}

const confirms = (b: Bench, request: SessionRequest) =>
  b.answer(b.send(request), { mailbox_id: "mailbox-1", log_id: "log-1", places: through(1n) });

function saysNothing(b: Bench): void {
  const request = b.requests.get(b.call);
  if (request === undefined) throw new Error("no call to answer");
  const refusal = { code: "other_mailbox", mailbox_id: "mailbox-1" };
  const request_id = b.call.toString(16).padStart(32, "0");
  b.judge.answered(b.call, { request_id, refusal }, request, [], b.seen);
}

test("a list for newer removals alone keeps the pause of its row, but not after a list under other rights, nor before the present rights are stored", () => {
  const words = new Map([
    ["A", { savedAt: 1, isOwed: true }],
    ["B", { savedAt: 2, isOwed: true }],
  ]);
  const storedList = { call: 1, rights: NOTHING.rights, list };
  const facts = { ...NOTHING, storedList, removals: { ...NOTHING.removals, words } };
  const request = {
    start: false as const,
    whole: false as const,
    new_session: false as const,
    base: null,
    add: [],
    remove: [],
    saved: ["A"],
  };
  for (const [isUnderOwn, rights, faults] of [
    [true, NOTHING.rights, 1],
    [false, NOTHING.rights, 0],
    [true, NOTHING.rights + 1, 0],
  ] as const) {
    const confirming = confirmingAfter(
      facts,
      request,
      { status: "changed", context_id: "context", list },
      { answers: 0, saves: 1, removals: 0, waits: 0 },
      { isUnderOwn, now: 1_000 }
    );
    const next = { ...request, saved: ["B"] };
    const now = { ...facts, confirming, rights };
    expect(confirmingFaults(now, next, 1_001)).toHaveLength(faults);
  }
});

test("one more try of a receipt goes from three seconds before the bound on, and no further one", () => {
  const again = "calls: one_at_a_time (receipt)";
  const refused = (after: number): Bench => {
    const b = handlesOne();
    ends(b, 7_000);
    b.send(receipt(1));
    saysNothing(b);
    b.now += after;
    b.send(receipt(1));
    return b;
  };
  expect(refused(3_999).judge.faults).toContain(again);
  const b = refused(4_000);
  expect(b.judge.faults).toEqual([]);
  saysNothing(b);
  b.now += 300;
  b.send(receipt(1));
  expect(b.judge.faults).toContain(again);
});

test("a try that is still out leaves no room for the last one", () => {
  const b = handlesOne();
  ends(b, 7_000);
  b.send(receipt(1));
  b.now += 4_000;
  b.send(receipt(1));
  expect(b.judge.faults).toContain("calls: one_at_a_time (receipt)");
});

test("the end may wait for the place of a page until a receipt has named it", () => {
  const b = new Bench();
  b.signed();
  b.answer(b.send(read), { ...page(), through: through(4n) });
  ends(b);
  expect(rests(b)).not.toContain(idle);
  b.answer(b.send(receipt(4)), { mailbox_id: "mailbox-1", log_id: "log-1", places: through(4n) });
  expect(rests(b)).toContain(idle);
});

test("the end may wait for the first page where a live copy has shown a handled message under a higher number", () => {
  for (const [id, isIdle] of [
    [ID(1), false],
    [ID(2), true],
  ] as const) {
    const b = handlesOne();
    const handled = { session: SESSION, seq: 1n, log_id: "log-1", log_seq: 2n, message_id: ID(1) };
    confirms(b, receipt(1, handled));
    b.judge.live("mailbox-2", 1n, ID(9));
    b.judge.live("mailbox-1", 4n, id);
    b.read([copy(1)]);
    confirms(b, receipt(1));
    b.judge.connects(b.now);
    b.send(read);
    ends(b);
    expect(rests(b).includes(idle)).toBe(isIdle);
  }
});

test("the end waits for a refusal of the next page, where this one names a further one and holds nothing back", () => {
  for (const [more, copies, isEarly] of [
    [true, [], true],
    [false, [], false],
    [true, [copy(1)], false],
  ] as const) {
    const b = reads([copy(1), copy(2)]);
    b.host = { ...b.host, refused: new Set([ID(2)]) };
    b.send(refuse(2n));
    b.judge.connects(b.now);
    b.answer(b.send(read), { ...page(copies), through: through(1n), more });
    ends(b);
    b.send(end);
    expect(b.judge.faults.includes(early)).toBe(isEarly);
  }
});

test("an end of one second leaves out no refusal, but for one that the present reading has not shown", () => {
  for (const isAnew of [false, true]) {
    const b = reads([]);
    b.judge.liveFrame(liveFrame(1), b.seen);
    b.judge.given(item, b.seen);
    if (isAnew) b.answer(b.send(read), page());
    b.host = { ...b.host, refused: new Set([ID(1)]) };
    ends(b, 1_000);
    b.send(end);
    expect(b.judge.faults.includes(unsaid)).toBe(!isAnew);
  }
});

test("a gap of a full record has to say that they slept, but where the library may have dropped its page and another one brings it", () => {
  const gap = {
    gap_id: "1".padStart(32, "0"),
    kind: "lost" as const,
    session: SESSION,
    mailbox_id: "mailbox-1",
    since: 1,
  };
  for (const [listResetThrough, word, again] of [
    [4, "has to", "has to"],
    [5, "if given", "may"],
  ] as const) {
    const facts = { ...NOTHING, listResetThrough, slept: { ...NOTHING.slept, from: 1 } };
    const full = { ...page(), gaps: [gap], gaps_full: true as const };
    const at = { host: { isAsked: false }, isLate: false, now: 1 };
    const brought = fullPageFacts(facts, 5, full, at);
    expect([...brought.slept.gaps.values()]).toEqual([word]);
    expect([...fullPageFacts(brought, 6, full, at).slept.gaps.values()]).toEqual([again]);
    const isTold = (followsSlept: boolean) => {
      const item = { kind: "gap", gap, ...(followsSlept ? { followsSlept } : {}) } as const;
      const seen = { ...new Bench().seen, host: { ...EMPTY_HOST, isAsked: true } };
      return deliveryFacts(brought, item, seen, 2).faults.length === 0;
    };
    expect([isTold(true), isTold(false)]).toEqual([true, false]);
  }
});

test("a read that has found no list beside a sign-in that is out may go again at once, and may wait like any such read", () => {
  const b = reads([]);
  b.judge.connects(b.now);
  b.judge.live("mailbox-2", 1n, ID(9));
  const refused = b.send(read);
  b.judge.live("mailbox-1", 4n, ID(1));
  b.judge.beaten({
    state: "known",
    mailbox_id: "mailbox-1",
    log_id: "log-2",
    list_seq: 1n,
    list_write: list.write,
    list_read: true,
    newest: new Map([[SESSION, 0n]]),
    taken_off: new Map(),
    gaps: false,
    given_again: false,
    replaces_wanted: true,
  });
  const signIn = b.send(start);
  b.refuse(refused, "no_list");
  b.answer(signIn, {
    status: "stored",
    list: { ...list, log_id: "log-2" },
    added: [],
    refused: [],
  });
  expect(rests(b)).toEqual([]);
  const late = "calls: no read asks at once which mailbox is the present one";
  b.now += 6_249;
  expect(rests(b)).toEqual([]);
  const soon = b.judge.copy();
  soon.sent(b.call + 1, read, "request-soon", b.seen);
  expect(soon.faults).toEqual([]);
  b.now += 1;
  expect(rests(b)).toEqual([late]);
});
