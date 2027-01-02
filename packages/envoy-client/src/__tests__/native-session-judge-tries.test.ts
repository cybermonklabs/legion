import { expect, test } from "bun:test";
import {
  Bench,
  copy,
  ID,
  list,
  liveFrame,
  page,
  read,
  start,
} from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import { holding, holdingSurely } from "../../test/native/session-judge/dropped";
import type { Facts } from "../../test/native/session-judge/facts";
import { forgets } from "../../test/native/session-judge/mailbox";
import { NOTHING } from "../../test/native/session-judge/nothing";
import type { SessionItem, SessionRequest } from "../../test/native/session-judge/types";

const item: SessionItem = { kind: "unreadable", messageId: ID(1), reason: { kind: "unreadable" } };
const through = (seq: bigint) => new Map([[SESSION, { seq, log_id: "log-1", log_seq: seq + 1n }]]);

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

const namesOtherLog = (b: Bench): void =>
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

function saysNothing(b: Bench, call: number): void {
  const request_id = call.toString(16).padStart(32, "0");
  const refusal = { code: "other_mailbox", mailbox_id: "mailbox-3" };
  b.judge.answered(call, { request_id, refusal }, read, [], b.seen);
}

test("the mail of a program that has just started stands still from its start on, also without a connection", () => {
  const soon =
    "silence: the host hears of a standstill, and nothing has stood still for two minutes";
  for (const [ms, faults] of [
    [120_000, []],
    [119_999, [soon]],
  ] as const) {
    const b = new Bench();
    b.judge.startsAnew(b.host, b.now);
    b.now += ms;
    b.judge.connects(b.now);
    b.judge.silent(true, b.seen);
    expect(b.judge.faults).toEqual([...faults]);
  }
});

test("a definite answer to one try of a list from before a sign-in was owed ends its other tries, and `unavailable` ends only its own", () => {
  const change: SessionRequest = {
    verb: "list",
    request: {
      start: false,
      whole: false,
      new_session: false,
      base: { log_id: "log-1", list_seq: 1n, write: list.write },
      add: ["ACME-2.>"],
      remove: [],
      saved: [],
    },
  };
  for (const isDefinite of [true, false]) {
    const b = reads([]);
    const first = b.send(change);
    b.now += 12_500;
    b.send(change);
    namesOtherLog(b);
    if (isDefinite) b.answer(first, { status: "no_list", last_write: null });
    else b.refuse(first, "unavailable", 1_000);
    b.send(start);
    expect(b.judge.faults.includes("calls: one_at_a_time (list)")).toBe(!isDefinite);
  }
});

test("`no_list` to an older try of a read that has its page may begin a sign-in, and `unavailable` may not", () => {
  for (const isLost of [true, false]) {
    const b = reads([]);
    b.judge.connects(b.now);
    const first = b.send(read);
    b.now += 6_250;
    b.answer(b.send(read), page());
    if (isLost) b.refuse(first, "no_list");
    else b.refuse(first, "unavailable", 1_000);
    const still = b.judge.copy();
    still.rests(b.seen);
    expect(still.faults).toEqual([]);
    b.send(start);
    expect(b.judge.faults.includes("calls: unowed_start (list)")).toBe(!isLost);
  }
});

test("the pause after an answer of no use outlasts the page of an older try that is dropped, and no page that counts", () => {
  const late = "calls: no read asks at once which mailbox is the present one";
  for (const isDropped of [true, false]) {
    const b = reads([]);
    b.judge.live("mailbox-2", 1n, ID(1));
    b.store = "mailbox-2";
    b.read([copy(1)]);
    b.judge.given(item, b.seen);
    b.judge.connects(b.now);
    b.judge.live("mailbox-1", 1n, ID(9));
    const first = b.send(read);
    b.now += 6_250;
    saysNothing(b, b.send(read));
    if (isDropped) b.judge.said(ID(1), "not-now", false, b.now);
    b.answer(first, page([copy(1)], "mailbox-2"));
    b.judge.live("mailbox-1", 2n, ID(8));
    expect(rests(b).includes(late)).toBe(!isDropped);
  }
});

test("a page to an older try of a read that has its page ends the pause that another try's answer of no use began, and no answer of no use does", () => {
  const early = "calls: one_at_a_time (mail)";
  for (const isPage of [true, false]) {
    const b = reads([]);
    b.judge.connects(b.now);
    const tries = [0, 6_250, 12_500].map((ms) => {
      b.now += ms;
      return b.send(read);
    });
    const [oldest = 0, older = 0, newest = 0] = tries;
    b.answer(older, page());
    saysNothing(b, newest);
    if (isPage) b.answer(oldest, page());
    else saysNothing(b, oldest);
    b.send(read);
    expect(b.judge.faults.includes(early)).toBe(!isPage);
  }
});

test("a wait that a dropped page has named holds the first read of the next connection, also where the page of a read that was out already names none", () => {
  for (const isOutAlready of [true, false]) {
    const b = reads([]);
    b.judge.connects(b.now);
    const lost = b.send(read);
    b.now += 6_250;
    b.refuse(b.send(read), "no_list");
    b.answer(b.send(start), { status: "stored", list, added: [], refused: [] });
    const names = () => b.answer(lost, page([], "mailbox-1", 1_000));
    if (!isOutAlready) {
      names();
      b.now += 1_000;
    }
    const next = b.send(read);
    if (isOutAlready) names();
    b.answer(next, page());
    expect(b.judge.faults).toEqual([]);
    b.judge.connects(b.now);
    const soon = b.judge.copy();
    soon.sent(b.call + 1, read, "request-soon", b.seen);
    expect(soon.faults).toEqual(isOutAlready ? ["calls: before_wait (mail)"] : []);
    expect(rests(b).includes("calls: the first read of a connection does not go at once")).toBe(
      !isOutAlready
    );
  }
});

test("a page with a gap that is still to be saved holds back the next one, and with it the refusals of that one", () => {
  const gap = {
    gap_id: "1".padStart(32, "0"),
    kind: "lost" as const,
    session: SESSION,
    mailbox_id: "mailbox-1",
    since: 1,
  };
  for (const gaps of [[], [gap]]) {
    const b = reads([copy(1), copy(2)]);
    b.host = { ...b.host, refused: new Set([ID(2)]) };
    b.send({
      verb: "refuse",
      request: {
        mailbox_id: "mailbox-1",
        session: SESSION,
        seq: 2n,
        reason: { kind: "host_refused" },
      },
    });
    b.judge.connects(b.now);
    b.answer(b.send(read), { ...page(), through: through(1n), more: true, gaps });
    b.judge.ends(b.now, b.now + 10_000);
    b.send({ verb: "list", request: { end: true, list_id: "list-1" } });
    expect(
      b.judge.faults.includes(
        "end: the end goes out before a receipt or a refusal that can still go"
      )
    ).toBe(gaps.length === 0);
  }
});

test("once the library may have forgotten a confirmed message, a dropped copy of it surely holds nothing", () => {
  const number = { seq: 1n, log_id: "log-1", log_seq: 2n };
  const shown = { store: "mailbox-1", at: 1, isLoose: false, isAway: false, isFinished: false };
  const facts: Facts = {
    ...NOTHING,
    store: "mailbox-1",
    pageThrough: number,
    taken: new Map([
      [ID(1), { store: "mailbox-1", seq: 1n, link: 1, confirmed: "known" }],
      [ID(2), { store: "mailbox-1", seq: 2n, link: 1 }],
    ]),
    dropped: new Map([
      ["mailbox-1/1", { ...shown, seq: 1n, id: ID(1) }],
      ["mailbox-1/2", { ...shown, seq: 2n, id: ID(2) }],
    ]),
  };
  const after = forgets(facts, new Bench().seen);
  expect(holding(after).map(({ id }) => id)).toEqual([ID(1), ID(2)]);
  expect(holdingSurely(after).map(({ id }) => id)).toEqual([ID(2)]);
});

test("a new reading need not name the second number of a message that the host got on this connection", () => {
  const omits = "calls: a new reading omits the highest dropped copy from reach";
  for (const isGiven of [true, false]) {
    const b = reads([]);
    b.judge.liveFrame(liveFrame(1), b.seen);
    if (isGiven) b.judge.given(item, b.seen);
    const headers = liveFrame(2).headers.map(
      ([name, value]) => [name, name === "Envoy-Message-Id" ? ID(1) : value] as const
    );
    b.judge.liveFrame({ ...liveFrame(2), headers }, b.seen);
    b.judge.sent(b.call + 1, read, "request-anew", b.seen);
    expect([isGiven, b.judge.faults.includes(omits)]).toEqual([isGiven, !isGiven]);
  }
});
