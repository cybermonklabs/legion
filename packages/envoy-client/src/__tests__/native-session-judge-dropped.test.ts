import { expect, test } from "bun:test";
import { Bench, copy, ID, page, read, receipt } from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import { OMITTED } from "../../test/native/session-judge/demands";
import { UNNAMED, UNTOUCHED } from "../../test/native/session-judge/dropped";
import type { Facts } from "../../test/native/session-judge/facts";
import { EMPTY_HOST } from "../../test/native/session-judge/host";
import { NOTHING } from "../../test/native/session-judge/nothing";
import { readSent } from "../../test/native/session-judge/read-sent";
import type { SessionItem, SessionRequest } from "../../test/native/session-judge/types";

const passes = "receipts: a place passes a message that only a dropped copy has shown";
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
  b.host = { ...b.host, open: [{ call: 1, name: ID(n), item: itemOf(n) }] };
}

function shownLate(): Bench {
  const b = new Bench();
  b.signed();
  const first = b.send(read);
  b.now += 10_000;
  b.answer(b.send(read), { ...page(), through: through(1) });
  b.answer(first, page([copy(1)]));
  return b;
}

test("a message that only a late page has shown holds the place", () => {
  const b = shownLate();
  b.send(receipt(1));
  expect(b.judge.faults).toContain(passes);
});

test("the page of a later read from the start settles it, whether it shows the message or not", () => {
  const b = shownLate();
  b.answer(b.send(read), { ...page(), through: through(1) });
  b.send(receipt(1));
  expect(b.judge.faults).not.toContain(passes);
});

const lost = "1: a page has brought a message, and the host never gets it";

test("a message that a page has brought has to reach the host, also where no later page shows it", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  b.copies = [];
  b.answer(b.send(read), { ...page(), through: through(1) });
  const given = b.judge.copy();
  expect(b.judge.mailMissing(b.seen, 0)).toContain(lost);
  given.given(itemOf(1), b.seen);
  expect(given.mailMissing(b.seen, 0)).not.toContain(lost);
});

test("it has to reach the host also where a live copy has come over a number in doubt since the read of its page went out", () => {
  const b = new Bench();
  b.signed();
  b.read([]);
  b.judge.live("mailbox-1", 1n, UNNAMED);
  const older = b.send(anew(1n));
  b.judge.live("mailbox-1", 1n, ID(3));
  const live = { mailbox_id: "mailbox-1", copy: { ...copy(1), message_id: ID(3) } };
  b.judge.liveCopy(live, true, b.seen);
  gives(b, 3);
  b.answer(older, page([copy(1), copy(2)]));
  b.answer(b.send(anew(2n)), { ...page(), through: through(2) });
  const given = b.judge.copy();
  expect(b.judge.mailMissing(b.seen, 0)).toContain(lost);
  for (const n of [1, 2]) given.given(itemOf(n), b.seen);
  expect(given.mailMissing(b.seen, 0)).not.toContain(lost);
});

test("what came with a late page, or before a new connection, need not reach it", () => {
  const late = shownLate();
  expect(late.judge.mailMissing(late.seen, 0)).not.toContain(lost);
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  b.judge.connects(b.now);
  expect(b.judge.mailMissing(b.seen, 0)).not.toContain(lost);
});

test("the live entry of a gap may hold the place until a page of a later read, and need not", () => {
  const b = new Bench();
  b.signed();
  const older = b.send(read);
  b.judge.live("mailbox-1", 1n, undefined);
  b.answer(older, { ...page(), through: through(1) });
  const waits = b.judge.copy();
  waits.rests(b.seen);
  expect(waits.faults.filter((fault) => fault.startsWith("receipts:"))).toEqual([]);
  b.send(receipt(1));
  expect(b.judge.faults).toEqual([]);
});

test("a page that begins behind its number, or ends before it, settles nothing", () => {
  const behind = shownLate();
  behind.answer(behind.send(from(1)), { ...page(), through: through(2) });
  behind.send(receipt(2));
  expect(behind.judge.faults).toContain(passes);
  const before = shownLate();
  before.answer(before.send(read), page());
  before.send(receipt(1));
  expect(before.judge.faults).toContain(passes);
});

test("a message that the host has finished holds nothing", () => {
  const b = shownLate();
  b.host = { ...b.host, handled: new Set([ID(1)]) };
  b.send(from(1));
  b.send(receipt(1));
  expect(b.judge.faults).not.toContain(passes);
});

test("a live copy that was dropped holds the place until a page of a later read goes over it", () => {
  const b = new Bench();
  b.signed();
  b.read();
  b.judge.live("mailbox-1", 2n, ID(2));
  b.judge.said(ID(1), "done", false, b.now);
  const early = b.judge.copy();
  early.sent(b.call + 1, receipt(2), "early", b.seen);
  expect(early.faults).toContain(passes);
  b.answer(b.send(from(0)), page([copy(1), copy(3)]));
  b.send(receipt(2));
  expect(b.judge.faults).not.toContain(passes);
});

const unread = "calls: no read goes over a message that only a dropped copy has shown";

test("the read that settles it is owed from the word on, and until a page has gone over the number", () => {
  const b = shownLate();
  const waiting = b.judge.copy();
  waiting.rests(b.seen);
  expect(waiting.faults).toContain(unread);
  b.answer(b.send(from(1)), { ...page(), through: through(2) });
  const behind = b.judge.copy();
  behind.rests(b.seen);
  expect(behind.faults).toContain(unread);
  b.answer(b.send(read), { ...page(), through: through(2) });
  b.judge.rests(b.seen);
  expect(b.judge.faults).not.toContain(unread);
});

const anew = (reach: bigint): SessionRequest => ({
  verb: "mail",
  request: { mailbox_id: "mailbox-1", after: new Map(), reach },
});

const settled = (b: Bench, place: number): void =>
  b.answer(b.send(receipt(place)), {
    mailbox_id: "mailbox-1",
    log_id: "log-1",
    places: through(place),
  });

test("a word on a number that the service has said is settled holds the place like any other", () => {
  const b = new Bench();
  b.signed();
  b.answer(b.send(read), { ...page(), through: through(2) });
  settled(b, 2);
  b.judge.live("mailbox-1", 2n, ID(2));
  const waiting = b.judge.copy();
  waiting.rests(b.seen);
  expect(waiting.faults).toContain(unread);
  b.answer(b.send(anew(2n)), { ...page(), through: through(2) });
  b.judge.rests(b.seen);
  expect(b.judge.faults).toEqual([]);
});

test("a finished message that the library may have forgotten asks for one read from the start, or for none", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  b.judge.said(ID(1), "done", false, b.now);
  b.host = { ...b.host, handled: new Set([ID(1)]) };
  settled(b, 1);
  b.judge.rests(b.seen);
  b.judge.live("mailbox-1", 1n, ID(1));
  b.judge.rests(b.seen);
  expect(b.judge.faults).toEqual([]);
  b.answer(b.send(anew(1n)), { ...page(), through: through(1) });
  b.judge.rests(b.seen);
  expect(b.judge.faults).toEqual([]);
});

const ahead = "calls: no read follows a word on a number above the reading";
const twice = "calls: a second read goes for one word on a number above the reading";

function standsAgain(): Bench {
  const b = new Bench();
  b.signed();
  b.answer(b.send(read), page());
  b.judge.live("mailbox-2", 1n, ID(9));
  b.answer(b.send(read), page([], "mailbox-2"));
  b.judge.live("mailbox-1", 1n, ID(1));
  const asks = b.send(read);
  b.judge.live("mailbox-1", 2n, ID(2));
  b.answer(asks, { ...page(), through: through(1) });
  return b;
}

test("a copy of a left mailbox that comes behind the read that leads back needs one read more, and only one", () => {
  const b = standsAgain();
  expect(b.judge.owed(b.seen)).toEqual([ahead]);
  b.answer(b.send(from(1)), { ...page(), through: through(1) });
  expect(b.judge.owed(b.seen)).toEqual([]);
  expect(b.judge.faults).toEqual([]);
  b.judge.sent(b.call + 1, from(1), `request-${b.call}`, b.seen);
  expect(b.judge.faults).toContain(twice);
});

test("a copy of a left mailbox asks for a read of its own beside an older word, whatever its number, and only for one", () => {
  const b = new Bench();
  b.signed();
  b.answer(b.send(read), page());
  b.judge.live("mailbox-2", 1n, ID(9));
  b.answer(b.send(read), page([], "mailbox-2"));
  b.judge.live("mailbox-1", 2n, ID(2));
  const asks = b.send(read);
  const alone = b.judge.copy();
  b.judge.live("mailbox-1", 1n, ID(1));
  const answer = { ...page(), through: through(1) };
  const answered = { request_id: asks.toString(16).padStart(32, "0"), result: answer };
  b.answer(asks, answer);
  b.answer(b.send(read), answer);
  expect(b.judge.faults).toEqual([]);
  b.judge.sent(b.call + 1, read, `request-${b.call}`, b.seen);
  expect(b.judge.faults).toContain(twice);
  alone.answered(asks, answered, read, [], b.seen);
  alone.sent(asks + 1, read, `request-${asks}`, b.seen);
  expect(alone.faults).toContain(twice);
});

test("its number holds the place until a page has gone over it, also once no read is owed", () => {
  const b = standsAgain();
  b.answer(b.send(from(1)), { ...page(), through: through(1) });
  const over = b.judge.copy();
  over.sent(b.call + 1, receipt(2), "receipt", b.seen);
  expect(over.faults).toContain(passes);
});

test("a read that had no answer goes again for the same word", () => {
  const b = standsAgain();
  b.send(from(1));
  b.now += 10_000;
  b.judge.sent(b.call + 1, from(1), `request-${b.call}`, b.seen);
  expect(b.judge.faults).not.toContain(twice);
});

test("each number of one message holds the place by itself", () => {
  const b = new Bench();
  b.signed();
  const asks = b.send(read);
  b.judge.live("mailbox-1", 1n, ID(1));
  b.judge.live("mailbox-1", 2n, ID(1));
  b.answer(asks, { ...page(), through: through(1) });
  b.send(receipt(1));
  expect(b.judge.faults).toContain(passes);
});

test("a message that the host has open holds its lower number, whatever a page goes over", () => {
  const b = new Bench();
  b.signed();
  const asks = b.send(read);
  b.judge.live("mailbox-1", 1n, ID(1));
  b.answer(asks, { ...page(), through: through(1) });
  gives(b, 1);
  b.answer(b.send(read), { ...page(), through: through(2) });
  b.send(receipt(1));
  expect(b.judge.faults).toContain(passes);
});

function openElsewhere(): Bench {
  const b = new Bench();
  b.signed();
  b.answer(b.send(read), page([copy(1)]));
  gives(b, 1);
  b.judge.live("mailbox-2", 2n, ID(9));
  return b;
}

test("a message that is open from another mailbox may hold its number here, once a page has gone over it", () => {
  const b = openElsewhere();
  b.store = "mailbox-2";
  b.judge.live("mailbox-2", 1n, ID(1));
  b.answer(b.send(read), { ...page([], "mailbox-2"), through: through(2) });
  const holds = b.judge.copy();
  holds.rests(b.seen);
  expect(holds.faults).toEqual([]);
  b.send(receipt(2, null, "mailbox-2"));
  expect(b.judge.faults).toEqual([]);
});

test("it holds its number there before such a page, and where the page shows it", () => {
  const before = openElsewhere();
  before.store = "mailbox-2";
  const asks = before.send(read);
  before.judge.live("mailbox-2", 1n, ID(1));
  before.answer(asks, { ...page([], "mailbox-2"), through: through(2) });
  before.send(receipt(2, null, "mailbox-2"));
  expect(before.judge.faults).toContain(passes);
  const shown = openElsewhere();
  shown.store = "mailbox-2";
  shown.answer(shown.send(read), { ...page([copy(1)], "mailbox-2"), through: through(2) });
  shown.send(receipt(2, null, "mailbox-2"));
  expect(shown.judge.faults).toContain("calls: unfinished (receipt)");
});

test("a late live copy of a message that a page has brought says nothing new, also where the host has put it off", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  const putOff = b.judge.copy();
  b.judge.live("mailbox-1", 1n, ID(1));
  b.judge.rests(b.seen);
  expect(b.judge.faults).not.toContain(unread);
  putOff.given(itemOf(1), b.seen);
  putOff.said(ID(1), "not-now", false, b.now);
  putOff.live("mailbox-1", 1n, ID(1));
  putOff.rests({ ...b.seen, now: b.now + 5_000 });
  expect(putOff.faults).not.toContain(unread);
});

const reach = "calls: a new reading omits the highest dropped copy from reach";

test("a read from the start names in reach only what the number of the library does not cover", () => {
  const b = new Bench();
  b.signed();
  b.answer(b.send(read), page([copy(1), copy(2)]));
  b.send(read);
  expect(b.judge.faults).not.toContain(reach);
  b.answer(b.call, page([copy(1)]));
  b.send(read);
  expect(b.judge.faults).toContain(reach);
});

test("a new reading names in reach the highest copy of the last one", () => {
  const b = new Bench();
  b.signed();
  b.answer(b.send(read), page([copy(1), copy(2)]));
  b.judge.connects();
  b.signed();
  b.send(read);
  expect(b.judge.faults).toContain(reach);
});

test("a message that the host has refused owes no read, since the host has had it", () => {
  const b = shownLate();
  b.host = { ...b.host, refused: new Set([ID(1)]) };
  b.judge.rests(b.seen);
  expect(b.judge.faults).not.toContain(unread);
});

test("a new reading need not name the second number of a message whose refusal is out, and has to name that of another one", () => {
  const store = "mailbox-1";
  const request = { mailbox_id: store, after: new Map() };
  const refusing = new Map([["refuse", { store, seq: 1n, id: ID(1) }]]);
  for (const id of [1, 9]) {
    const late = { copy: { ...copy(3), message_id: ID(id) }, store, call: undefined };
    const facts: Facts = {
      ...NOTHING,
      store,
      refusing,
      copies: [{ ...UNTOUCHED, ...late, link: 0, signIn: 0 }],
      had: { ...NOTHING.had, store, seq: 1n },
      pageThrough: { seq: 3n, log_id: "log-1", log_seq: 4n },
    };
    const { faults } = readSent(facts, 1, request, "text", EMPTY_HOST, 0);
    expect(faults.includes(OMITTED)).toBe(id === 9);
  }
});

/** The host has handled two messages, and the page after a break ends below their numbers. Then a third one comes live under the
 * number of the first. */
function comesInTheirPlace(isMore = false): { readonly b: Bench; readonly older: number } {
  const b = new Bench();
  b.signed();
  b.read([copy(1), copy(2)]);
  for (const n of [1, 2]) b.judge.said(ID(n), "done", false, b.now);
  b.host = { ...EMPTY_HOST, handled: new Set([ID(1), ID(2)]) };
  return { b, older: showsThird(b, 2n, isMore) };
}

function showsThird(b: Bench, reach: bigint, isMore = false): number {
  b.copies = [{ ...copy(1), message_id: ID(3) }];
  b.judge.connects(b.now);
  b.answer(b.send(anew(reach)), { ...page(), more: isMore });
  const older = b.send(from(0));
  b.judge.live("mailbox-1", 1n, ID(3));
  const live = { mailbox_id: "mailbox-1", copy: { ...copy(1), message_id: ID(3) } };
  b.judge.liveCopy(live, true, b.seen);
  return older;
}

test("a live copy in line goes on behind a page that ends below a known number, and not behind one that says more", () => {
  const beyond = "calls: beyond_reading (mail)";
  const short = comesInTheirPlace().b;
  short.send(from(1));
  expect(short.judge.faults).not.toContain(beyond);
  const open = comesInTheirPlace(true).b;
  open.send(from(1));
  expect(open.judge.faults).toContain(beyond);
});

function handlesThird(b: Bench, older: number): void {
  b.judge.given(itemOf(3), b.seen);
  b.judge.said(ID(3), "done", false, b.now);
  b.host = { ...b.host, handled: new Set([...b.host.handled, ID(3)]) };
  b.answer(older, page(b.copies));
}

test("a live copy under the number of an unfinished message holds the place until the page of a later read", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  gives(b, 1);
  b.judge.said(ID(1), "not-now", false, b.now);
  b.host = EMPTY_HOST;
  handlesThird(b, showsThird(b, 1n));
  const early = b.judge.copy();
  early.sent(b.call + 1, receipt(1), "early", b.seen);
  expect(early.faults).toEqual([passes]);
  b.answer(b.send(anew(1n)), page(b.copies));
  b.send(receipt(1));
  expect(b.judge.faults).toEqual([]);
});

test("a live copy under the number of a finished message may hold the place so, and need not", () => {
  const { b, older } = comesInTheirPlace();
  handlesThird(b, older);
  const waits = b.judge.copy();
  waits.rests(b.seen);
  expect(waits.faults).toEqual([]);
  b.send(receipt(1));
  expect(b.judge.faults).toEqual([]);
});
