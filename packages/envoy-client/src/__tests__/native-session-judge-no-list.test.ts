import { expect, test } from "bun:test";
import { Bench, list, page } from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import { LATE } from "../../test/native/session-judge/overtaken";
import type { ListRequest, SessionRequest } from "../../test/native/session-judge/types";

const early = "calls: a change that has found no list again goes before its pause";
const PAUSES_MS = [0, 5_000, 10_000, 20_000, 30_000, 30_000];

const named: SessionRequest = {
  verb: "mail",
  request: { mailbox_id: "mailbox-1", after: new Map([[SESSION, 0n]]) },
};

const listOf = (
  b: Bench,
  change: Partial<Exclude<ListRequest, { readonly end: true }>>
): SessionRequest => ({
  verb: "list",
  request: {
    start: false,
    whole: false,
    new_session: false,
    base: { log_id: "log-1", list_seq: b.host.at?.listSeq ?? 0n, write: list.write },
    add: [],
    remove: [],
    saved: [],
    ...change,
  },
});

const change = (b: Bench): number => b.send(listOf(b, { add: ["T"] }));

function loses(b: Bench, isOnAnsweredBase = false): void {
  b.answer(change(b), { status: "no_list", last_write: null });
  b.host = { ...b.host, isAsked: true };
  let call = b.send(listOf(b, { start: true, whole: true, last_write: null }));
  const list_seq = (b.host.at?.listSeq ?? 0n) + 1n;
  if (isOnAnsweredBase) {
    const { log_id, list_seq } = { ...list, list_seq: b.host.at?.listSeq ?? 0n };
    b.answer(call, {
      status: "changed",
      list: { ...list, log_id, list_seq },
      context_id: "context",
    });
    call = b.send(listOf(b, { start: true }));
    b.now += 1_000;
  }
  b.answer(call, { status: "stored", list: { ...list, list_seq }, added: [], refused: [] });
  const at = { logId: "log-1", listSeq: list_seq, write: list.write };
  const after = { ...b.host, at };
  const news = { answered: [], refused: [], takenOff: [], takenOn: [] };
  b.judge.saved({ ...news, list: { topics: [], leavesOut: [], at } }, b.host, after);
  b.host = after;
  b.answer(b.send(named), page());
  b.judge.rests(b.seen);
}

function lost(times: number, isOnAnsweredBase = false): Bench {
  const b = new Bench();
  b.signed();
  b.read();
  b.host = {
    ...b.host,
    at: { logId: "log-1", listSeq: 1n, write: list.write },
    wish: new Set(["T"]),
    changes: [{ id: "c1", topic: "T", kind: "follow" }],
  };
  for (let nth = 0; nth < times; nth += 1) {
    b.now += nth === 0 ? 0 : (PAUSES_MS[nth - 1] ?? 0);
    loses(b, isOnAnsweredBase && nth === times - 1);
  }
  return b;
}

function rests(b: Bench): readonly string[] {
  b.judge.rests(b.seen);
  return b.judge.faults;
}

for (const [index, pause] of PAUSES_MS.entries()) {
  const times = index + 1;
  test(`a change that has found no list ${times} times goes ${pause / 1000} seconds after the whole list is stored, and at most a quarter later`, () => {
    if (pause > 0) {
      const soon = lost(times);
      soon.now += pause - 1;
      expect(rests(soon)).toEqual([]);
      change(soon);
      expect(soon.judge.faults).toEqual([early]);
      const late = lost(times);
      late.now += pause * 1.25;
      expect(rests(late)).toEqual([LATE]);
    }
    const due = lost(times);
    due.now += pause;
    change(due);
    expect(due.judge.faults).toEqual([]);
  });
}

test("the pause of such a change begins when the recovery is stored, also on an answered base", () => {
  const b = lost(2, true);
  b.now += 4_999;
  change(b);
  expect(b.judge.faults).toEqual([early]);
});

test("a change that the host makes during such a pause may go at once, with what waits, or wait for the next try", () => {
  const b = lost(3);
  b.host = {
    ...b.host,
    wish: new Set(["T", "U"]),
    changes: [...b.host.changes, { id: "c2", topic: "U", kind: "follow" }],
  };
  const waits = new Bench();
  Object.assign(waits, { ...b, judge: b.judge.copy(), requests: new Map(b.requests) });
  waits.now += 10_000;
  expect(rests(waits)).toEqual([]);
  b.send(listOf(b, { add: ["T", "U"] }));
  expect(b.judge.faults).toEqual([]);
});

test("a new connection lets such a change go once before its pause, or not", () => {
  const b = lost(3);
  b.judge.connects(b.now);
  b.read();
  b.now += 10_000;
  expect(rests(b)).toEqual([]);
  b.now -= 10_000;
  loses(b);
  expect(b.judge.faults).toEqual([]);
  change(b);
  expect(b.judge.faults).toEqual([early]);
});

test("a change that is stored ends the count", () => {
  const b = lost(3);
  b.now += 10_000;
  const list_seq = (b.host.at?.listSeq ?? 0n) + 1n;
  b.answer(change(b), {
    status: "stored",
    list: { ...list, list_seq },
    added: [],
    refused: [],
  });
  b.host = { ...b.host, at: { logId: "log-1", listSeq: list_seq, write: list.write } };
  loses(b);
  change(b);
  expect(b.judge.faults).toEqual([]);
});

test("a page of a left mailbox ends the row of reads that found no list, and two in a row after it wait", () => {
  const again = "calls: a read that has found no list twice goes again before its pause";
  const anyRead: SessionRequest = { verb: "mail", request: { after: new Map() } };
  const findsNone = (b: Bench): void => {
    b.refuse(b.send(anyRead), "no_list");
    b.answer(b.send(listOf(b, { start: true })), {
      status: "stored",
      list,
      added: [],
      refused: [],
    });
  };
  for (const [isPaged, more] of [
    [false, 1],
    [true, 1],
    [true, 2],
  ] as const) {
    const b = new Bench();
    b.signed();
    b.read();
    b.judge.connects(b.now);
    findsNone(b);
    if (isPaged) {
      const old = b.send(named);
      b.judge.live("mailbox-2", 1n, undefined);
      b.answer(old, page());
    }
    for (let nth = 0; nth < more; nth += 1) findsNone(b);
    b.send(anyRead);
    expect([isPaged, more, b.judge.faults.includes(again)]).toEqual([
      isPaged,
      more,
      !isPaged || more > 1,
    ]);
  }
});
