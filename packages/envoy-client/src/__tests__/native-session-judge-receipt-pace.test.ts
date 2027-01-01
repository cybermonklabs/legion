import { expect, test } from "bun:test";
import { gapIdOf } from "../../test/native/hex-id";
import { gap } from "../../test/native/session-bench";
import { Bench, copy, ID, page, receipt } from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import { gapName } from "../../test/native/session-judge/host";
import type { SessionRequest } from "../../test/native/session-judge/types";

const owed = "receipts: a gap that the host has saved does not go at once";
const early = "receipts: a place that an answer showed lower goes again before its pause";
const lower = "receipts: a place that an answer showed lower never goes again";
const idle = "end: the end of the list waits for something else than a sign-in that is out";
const place = (seq: number) => ({ seq: BigInt(seq), log_id: "log-1", log_seq: BigInt(seq + 1) });

const readFrom = (seq: number): SessionRequest => ({
  verb: "mail",
  request: { mailbox_id: "mailbox-1", after: new Map([[SESSION, BigInt(seq)]]) },
});

function confirms(...gaps: readonly ReturnType<typeof gap>[]): SessionRequest {
  const { request } = receipt(1) as Extract<SessionRequest, { verb: "receipt" }>;
  return { verb: "receipt", request: { ...request, gaps: gaps.map(gapIdOf) } };
}

function saves(b: Bench, one: ReturnType<typeof gap>): void {
  b.judge.given({ kind: "gap", gap: one }, b.seen);
  b.judge.said(gapName(one), "done", true, b.now);
  b.host = { ...b.host, gaps: new Set([...b.host.gaps, gapName(one)]) };
}

function repeats(): Bench {
  const b = new Bench();
  b.signed();
  b.copies = [copy(1)];
  b.host = { ...b.host, handled: new Set([ID(1)]) };
  const read = b.send({ verb: "mail", request: { after: new Map() } });
  b.answer(read, { ...page([copy(1)]), gaps: [gap()] });
  saves(b, gap());
  b.answer(b.send(confirms(gap())), {
    mailbox_id: "mailbox-1",
    log_id: "log-1",
    places: new Map([[SESSION, place(0)]]),
  });
  b.answer(b.send(readFrom(1)), {
    ...page(),
    through: new Map([[SESSION, place(1)]]),
    gaps: [gap()],
  });
  return b;
}

test("a gap that a receipt has named waits with the place that was answered lower, and no longer", () => {
  const b = repeats();
  b.judge.rests(b.seen);
  expect(b.judge.faults).toEqual([]);
  b.now += 6_250;
  b.judge.rests(b.seen);
  expect(b.judge.faults).toEqual([lower, owed]);
});

test("a receipt for nothing but such a gap goes before the pause of the place is over", () => {
  const b = repeats();
  b.now += 4_999;
  b.send(confirms(gap()));
  expect(b.judge.faults).toEqual([early]);
});

test("a gap that no receipt has named goes at once, also during that pause", () => {
  const b = repeats();
  b.answer(b.send(readFrom(1)), {
    ...page(),
    through: new Map([[SESSION, place(1)]]),
    gaps: [gap(), gap(20)],
  });
  saves(b, gap(20));
  const silent = b.judge.copy();
  silent.rests(b.seen);
  expect(silent.faults).toEqual([owed]);
  b.send(confirms(gap(), gap(20)));
  expect(b.judge.faults).toEqual([]);
});

test("the end waits for the repeat of such a gap only if its pause is over before the bound", () => {
  for (const [bound, isIdle] of [
    [10_000, false],
    [4_000, true],
  ] as const) {
    const b = repeats();
    b.judge.ends(b.now, b.now + bound);
    b.judge.rests(b.seen);
    expect(b.judge.faults.includes(idle)).toBe(isIdle);
  }
});

test("while the program ends, a place that was answered lower goes one last time before its pause, and no further one", () => {
  for (const [after, isEarly] of [
    [2_999, true],
    [3_000, false],
  ] as const) {
    const b = repeats();
    b.judge.ends(b.now, b.now + 6_000);
    b.now += after;
    const last = b.send(confirms(gap()));
    expect(b.judge.faults).toEqual(isEarly ? [early] : []);
    b.answer(last, {
      mailbox_id: "mailbox-1",
      log_id: "log-1",
      places: new Map([[SESSION, place(0)]]),
    });
    b.now += 300;
    b.send(confirms(gap()));
    expect(b.judge.faults).toContain(early);
  }
});

test("an answer to a receipt from before an answered one ends no pause of the newest", () => {
  const early = "calls: one_at_a_time (receipt)";
  for (const isAnswered of [false, true]) {
    const b = new Bench();
    b.signed();
    b.read([copy(1)]);
    b.host = { ...b.host, handled: new Set([ID(1)]) };
    const { request } = receipt(1) as Extract<SessionRequest, { verb: "receipt" }>;
    const present: SessionRequest = {
      verb: "receipt",
      request: { ...request, mailbox_id: "mailbox-2" },
    };
    const hears = (call: number, to: SessionRequest) =>
      b.judge.answered(
        call,
        {
          request_id: call.toString(16).padStart(32, "0"),
          refusal: { code: "other_mailbox", mailbox_id: "mailbox-2" },
        },
        to,
        [],
        b.seen
      );
    const oldest = b.send(receipt(1));
    b.now += 6_250;
    const older = b.send(receipt(1));
    if (isAnswered) hears(older, receipt(1));
    b.store = "mailbox-2";
    b.judge.live("mailbox-2", 1n, ID(1));
    b.read([copy(1)]);
    if (!isAnswered) b.now += 12_500;
    hears(b.send(present), present);
    hears(oldest, receipt(1));
    b.send(present);
    expect(b.judge.faults.includes(early)).toBe(isAnswered);
  }
});

test("such a gap waits too where the lower answer came to a receipt that named no place", () => {
  const b = repeats();
  b.now += 6_250;
  const isBack = { ...page(), through: new Map([[SESSION, place(0)]]), gaps: [gap()] };
  const anew = { mailbox_id: "mailbox-1", after: new Map() };
  b.answer(b.send({ verb: "mail", request: anew }), isBack);
  const { request } = receipt() as Extract<SessionRequest, { verb: "receipt" }>;
  const alone: SessionRequest = {
    verb: "receipt",
    request: { ...request, places: new Map(), gaps: [gapIdOf(gap())] },
  };
  b.answer(b.send(alone), {
    mailbox_id: "mailbox-1",
    log_id: "log-1",
    places: new Map([[SESSION, place(0)]]),
  });
  b.answer(b.send(readFrom(0)), isBack);
  b.judge.rests(b.seen);
  expect(b.judge.faults).toEqual([]);
  const hasty = new Bench();
  Object.assign(hasty, { ...b, judge: b.judge.copy(), requests: new Map(b.requests) });
  hasty.now += 4_999;
  hasty.send(alone);
  expect(hasty.judge.faults).toEqual([
    "receipts: a gap that a receipt has named goes again before its pause",
  ]);
  b.now += 12_500;
  b.judge.rests(b.seen);
  expect(b.judge.faults).toEqual([owed]);
});

test("the end waits for a receipt that the service calls malformed, and for no pause that is longer", () => {
  for (const isMalformed of [false, true]) {
    const b = repeats();
    b.answer(b.send(readFrom(1)), {
      ...page(),
      through: new Map([[SESSION, place(1)]]),
      gaps: [gap(), gap(20)],
    });
    saves(b, gap(20));
    const call = b.send(confirms(gap(20)));
    if (isMalformed) b.refuse(call, "bad_request");
    else
      b.answer(call, {
        mailbox_id: "mailbox-1",
        log_id: "log-1",
        places: new Map([[SESSION, place(0)]]),
      });
    b.judge.ends(b.now, b.now + 4_000);
    b.judge.rests(b.seen);
    expect(b.judge.faults).toEqual(isMalformed ? [] : [idle]);
  }
});

test("a receipt called malformed goes again at once after the regular heartbeat, and waits after the next lower answer", () => {
  const answer = {
    mailbox_id: "mailbox-1",
    log_id: "log-1",
    places: new Map([[SESSION, place(0)]]),
  };
  for (const [isMalformed, isLower] of [
    [false, false],
    [true, false],
    [true, true],
  ] as const) {
    const b = repeats();
    b.answer(b.send(readFrom(1)), {
      ...page(),
      through: new Map([[SESSION, place(1)]]),
      gaps: [gap(), gap(20)],
    });
    saves(b, gap(20));
    const call = b.send(confirms(gap(20)));
    if (isMalformed) b.refuse(call, "bad_request");
    else b.answer(call, answer);
    b.judge.regular(b.now);
    const again = b.send(confirms(gap(20)));
    if (isLower) {
      b.answer(again, answer);
      b.send(confirms(gap(20)));
    }
    expect(b.judge.faults).toEqual(isMalformed && !isLower ? [] : [early]);
  }
});

const saysNothing = (b: Bench, call: number): void => {
  const request = b.requests.get(call);
  if (request === undefined) throw new Error("no call to answer");
  const request_id = call.toString(16).padStart(32, "0");
  b.judge.answered(
    call,
    { request_id, refusal: { code: "other_mailbox", mailbox_id: "mailbox-1" } },
    request,
    [],
    b.seen
  );
};

test("the answer to an older receipt leaves the pause of a newer one whose answer was of no use", () => {
  const again = "calls: one_at_a_time (receipt)";
  for (const isNewerOut of [false, true]) {
    const b = new Bench();
    b.signed();
    b.read([copy(1), copy(2)]);
    b.host = { ...b.host, handled: new Set([ID(1)]) };
    const older = b.send(receipt(1));
    b.now += 6_250;
    b.host = { ...b.host, handled: new Set([ID(1), ID(2)]) };
    b.judge.said(ID(2), "done", false, b.now);
    if (isNewerOut) saysNothing(b, b.send(receipt(2)));
    b.answer(older, {
      mailbox_id: "mailbox-1",
      log_id: "log-1",
      places: new Map([[SESSION, place(1)]]),
    });
    b.judge.rests(b.seen);
    const unsent = "receipts: a place that was never sent does not go at once";
    expect(b.judge.faults.includes(unsent)).toBe(!isNewerOut);
    b.send(receipt(2));
    expect(b.judge.faults.includes(again)).toBe(isNewerOut);
  }
});

test("the answer to an older try of a receipt may end the pause of a newer try of the same one, and of no other receipt", () => {
  const again = "calls: one_at_a_time (receipt)";
  for (const [seq, lower] of [
    [1, 0],
    [1, 1],
    [2, 0],
  ] as const) {
    const b = new Bench();
    b.signed();
    b.read([copy(1), copy(2)]);
    b.host = { ...b.host, handled: new Set([ID(1)]) };
    const older = b.send(receipt(1));
    b.now += 6_250;
    if (seq === 1) saysNothing(b, b.send(receipt(seq)));
    b.host = { ...b.host, handled: new Set([ID(1), ID(2)]) };
    b.judge.said(ID(2), "done", false, b.now);
    if (seq === 2) saysNothing(b, b.send(receipt(seq)));
    b.answer(older, {
      mailbox_id: "mailbox-1",
      log_id: "log-1",
      places: new Map([[SESSION, place(lower)]]),
    });
    b.judge.rests(b.seen);
    expect(b.judge.faults).toEqual([]);
    b.send(receipt(2));
    expect(b.judge.faults).toEqual(seq === 1 ? [] : [again]);
  }
});

test("a wait that the service names to an older receipt holds the next one, also where a newer one has heard of another mailbox", () => {
  const early = "calls: before_wait (receipt)";
  for (const isNamed of [false, true]) {
    const b = new Bench();
    b.signed();
    b.read([copy(1)]);
    b.host = { ...b.host, handled: new Set([ID(1)]) };
    const older = b.send(receipt(1));
    b.now += 6_250;
    b.refuse(b.send(receipt(1)), "unavailable");
    b.now += 6_250;
    const newer = b.send(receipt(1));
    const request = b.requests.get(newer);
    if (request === undefined) throw new Error("no receipt");
    b.judge.answered(
      newer,
      {
        request_id: newer.toString(16).padStart(32, "0"),
        refusal: { code: "other_mailbox", mailbox_id: "mailbox-2" },
      },
      request,
      [],
      b.seen
    );
    if (isNamed) b.refuse(older, "unavailable", 60_000);
    b.store = "mailbox-2";
    b.read([copy(1)]);
    b.now += 40_000;
    b.send(receipt(1, null, "mailbox-2"));
    expect(b.judge.faults.includes(early)).toBe(isNamed);
  }
});

test("a place whose receipt an earlier connection has lost goes at once on the new one", () => {
  const unsent = "receipts: a place that was never sent does not go at once";
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  b.host = { ...b.host, handled: new Set([ID(1)]) };
  b.send(receipt(1));
  b.judge.rests(b.seen);
  expect(b.judge.faults).toEqual([]);
  b.judge.connects(b.now);
  b.answer(b.send({ verb: "mail", request: { after: new Map() } }), page([copy(1)]));
  b.judge.rests(b.seen);
  expect(b.judge.faults).toContain(unsent);
});
