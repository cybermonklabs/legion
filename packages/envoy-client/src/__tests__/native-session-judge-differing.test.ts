import { expect, test } from "bun:test";
import { Bench, copy, ID, NOW, page, read, receipt } from "../../test/native/session-judge/cases";
import type { SessionAnswer, SessionRequest } from "../../test/native/session-judge/types";

const tooEarly = (verb: string) =>
  `calls: a call that has heard of another mailbox goes again before its pause (${verb})`;
const named: SessionRequest = {
  verb: "mail",
  request: { mailbox_id: "mailbox-1", after: new Map([[copy(1).session, 1n]]) },
};
const refuse: SessionRequest = {
  verb: "refuse",
  request: {
    mailbox_id: "mailbox-1",
    session: copy(1).session,
    seq: 1n,
    reason: { kind: "host_refused" },
  },
};

function hears(b: Bench, call: number, request: SessionRequest, store = "mailbox-2"): void {
  const answer: SessionAnswer = {
    request_id: call.toString(16).padStart(32, "0"),
    refusal: { code: "other_mailbox", mailbox_id: store },
  };
  b.judge.answered(call, answer, request, [], b.seen);
}

function begins(): Bench {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  return b;
}

function returns(b: Bench): void {
  b.answer(b.send(read), page([copy(1)]));
}

for (const request of [named, receipt(1), refuse])
  test(`after other_mailbox a ${request.verb} for the same mailbox goes 5, 10 and 20 seconds later`, () => {
    const b = begins();
    let at = NOW;
    for (const pause of [0, 5_000, 10_000, 20_000]) {
      const early = new Bench();
      Object.assign(early, { ...b, judge: b.judge.copy(), requests: new Map(b.requests) });
      early.now = at + pause - 1;
      if (pause > 0) {
        early.send(request);
        expect(early.judge.faults).toContain(tooEarly(request.verb));
      }
      at += pause;
      b.now = at;
      hears(b, b.send(request), request);
      expect(b.judge.faults).not.toContain(tooEarly(request.verb));
      returns(b);
    }
  });

test("a new connection lets one such call go at once, and the count goes on", () => {
  const b = begins();
  hears(b, b.send(receipt(1)), receipt(1));
  returns(b);
  b.judge.connects(b.now);
  b.answer(b.send(read), page([copy(1)]));
  hears(b, b.send(receipt(1)), receipt(1));
  expect(b.judge.faults).not.toContain(tooEarly("receipt"));
  returns(b);
  b.now = NOW + 9_999;
  b.send(receipt(1));
  expect(b.judge.faults).toContain(tooEarly("receipt"));
});

for (const request of [receipt(1), refuse])
  test(`the pause holds each ${request.verb} after the one that a new connection lets go, also where that one has no answer`, () => {
    for (const ms of [9_999, 10_000]) {
      const b = begins();
      hears(b, b.send(request), request);
      returns(b);
      b.now = NOW + 5_000;
      hears(b, b.send(request), request);
      returns(b);
      b.judge.connects(b.now);
      b.answer(b.send(read), page([copy(1)]));
      b.send(request);
      expect(b.judge.faults).not.toContain(tooEarly(request.verb));
      b.now = NOW + 5_000 + ms;
      b.send(request);
      expect(b.judge.faults.includes(tooEarly(request.verb))).toBe(ms < 10_000);
    }
  });

test("an answer that says how such a call went ends the count, and no page of a read without a name does", () => {
  const b = begins();
  hears(b, b.send(receipt(1)), receipt(1));
  returns(b);
  b.now = NOW + 5_000;
  const place = { seq: 1n, log_id: "log-1", log_seq: 2n };
  b.answer(b.send(receipt(1)), {
    mailbox_id: "mailbox-1",
    log_id: "log-1",
    places: new Map([[copy(1).session, place]]),
  });
  b.send(receipt(1));
  expect(b.judge.faults).not.toContain(tooEarly("receipt"));
});

const still = "silence: the reads stand still for two minutes, and the host does not hear of it";
const nothing =
  "silence: the host hears of a standstill, and nothing has stood still for two minutes";

function showsAgain(hasSecondNumber = false): Bench {
  const b = begins();
  b.judge.given({ kind: "unreadable", messageId: ID(1), reason: { kind: "unreadable" } }, b.seen);
  b.judge.said(ID(1), "done", false, b.now);
  b.host = { ...b.host, handled: new Set([ID(1)]) };
  b.answer(b.send(receipt(1)), {
    mailbox_id: "mailbox-1",
    log_id: "log-1",
    places: new Map([[copy(1).session, { seq: 1n, log_id: "log-1", log_seq: 2n }]]),
  });
  b.judge.rests(b.seen);
  if (hasSecondNumber) b.judge.live("mailbox-1", 2n, ID(1));
  b.judge.live("mailbox-1", 3n, ID(3));
  const call = b.send(read);
  b.now = NOW + 60_000;
  b.answer(call, page([copy(1)]));
  b.send(named);
  return b;
}

for (const [seconds, faults] of [
  [119, [nothing]],
  [120, []],
  [180, []],
] as const)
  test(`where a page shows only what may be forgotten, the host may hear of the standstill after ${seconds} seconds: ${faults.length === 0}`, () => {
    const b = showsAgain();
    b.now = NOW + seconds * 1_000;
    b.judge.silent(true, b.seen);
    expect(b.judge.faults.filter((fault) => fault.startsWith("silence"))).toEqual([...faults]);
  });

test("where a page shows only what may be forgotten, the host has to hear two minutes after it, also where a second number of it came live", () => {
  for (const hasSecondNumber of [false, true]) {
    const b = showsAgain(hasSecondNumber);
    b.now = NOW + 179_999;
    b.judge.rests(b.seen);
    expect(b.judge.faults).not.toContain(still);
    b.now = NOW + 180_000;
    b.judge.rests(b.seen);
    expect(b.judge.faults).toContain(still);
  }
});

test("the end waits for a receipt whose pause after other_mailbox is over before the bound, and for no longer one", () => {
  const end: SessionRequest = { verb: "list", request: { end: true, list_id: "list-1" } };
  for (const [rounds, isEarly] of [
    [1, true],
    [2, false],
  ] as const) {
    const b = begins();
    b.judge.given({ kind: "unreadable", messageId: ID(1), reason: { kind: "unreadable" } }, b.seen);
    b.judge.said(ID(1), "done", false, b.now);
    b.host = { ...b.host, handled: new Set([ID(1)]) };
    for (let round = 0; round < rounds; round += 1) {
      b.now += round * 5_000;
      hears(b, b.send(receipt(1)), receipt(1));
      returns(b);
    }
    b.judge.ends(b.now, b.now + 10_000);
    b.send(end);
    const early = "end: the end goes out before a receipt or a refusal that can still go";
    expect(b.judge.faults.includes(early)).toBe(isEarly);
  }
});

test("the read from the start that a dropped copy asks for names its number as reach", () => {
  const unnamed = "calls: the read for a dropped copy does not name its number as reach";
  for (const [reach, faults] of [
    [undefined, [unnamed]],
    [2n, []],
  ] as const) {
    const b = new Bench();
    b.signed();
    b.read([copy(1), copy(3)]);
    b.judge.live("mailbox-1", 2n, ID(2));
    b.send({
      verb: "mail",
      request: { mailbox_id: "mailbox-1", after: new Map(), ...(reach && { reach }) },
    });
    expect(b.judge.faults.filter((fault) => fault === unnamed)).toEqual([...faults]);
  }
});
