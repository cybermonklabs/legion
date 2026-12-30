import { expect, test } from "bun:test";
import { Bench, list } from "../../test/native/session-judge/cases";
import { LATE } from "../../test/native/session-judge/overtaken";
import type { SessionRequest } from "../../test/native/session-judge/types";

const early = "calls: a list that another program has overtaken again goes before its pause";

const follow = (seq: bigint): SessionRequest => ({
  verb: "list",
  request: {
    start: false,
    whole: false,
    new_session: false,
    base: { log_id: "log-1", list_seq: seq },
    add: ["T"],
    remove: [],
    saved: [],
  },
});

const send = (b: Bench): number => b.send(follow(b.host.at?.listSeq ?? 0n));

function rests(b: Bench): readonly string[] {
  b.judge.rests(b.seen);
  return b.judge.faults;
}

function hearsChanged(b: Bench): void {
  const call = send(b);
  const list_seq = (b.host.at?.listSeq ?? 0n) + 1n;
  b.answer(call, { status: "changed", list: { ...list, list_seq }, context_id: "context" });
  const at = { logId: "log-1", listSeq: list_seq };
  const after = { ...b.host, at };
  const news = { answered: [], refused: [], takenOff: [], takenOn: [] };
  b.judge.saved({ ...news, list: { topics: [], leavesOut: [], at } }, b.host, after);
  b.host = after;
  b.judge.rests(b.seen);
}

function overtaken(times: number): Bench {
  const b = new Bench();
  b.signed();
  b.read();
  b.host = {
    ...b.host,
    at: { logId: "log-1", listSeq: 1n },
    wish: new Set(["T"]),
    changes: [{ id: "c1", topic: "T", kind: "follow" }],
  };
  for (let nth = 1; nth <= times; nth += 1) {
    b.now += [0, 0, 5_000, 10_000, 20_000, 30_000][nth - 1] ?? 30_000;
    hearsChanged(b);
  }
  return b;
}

test("the first retry of an overtaken list goes at once", () => {
  const b = overtaken(1);
  send(b);
  expect(b.judge.faults).toEqual([]);
});

for (const [times, pause] of [
  [2, 5_000],
  [3, 10_000],
  [4, 20_000],
  [5, 30_000],
  [6, 30_000],
] as const)
  test(`after ${times} overtaken lists the next one waits ${pause / 1000} seconds, and at most a quarter more`, () => {
    const soon = overtaken(times);
    soon.now += pause - 1;
    expect(rests(soon)).toEqual([]);
    send(soon);
    expect(soon.judge.faults).toEqual([early]);
    const due = overtaken(times);
    due.now += pause;
    send(due);
    expect(due.judge.faults).toEqual([]);
    const late = overtaken(times);
    late.now += pause * 1.25;
    expect(rests(late)).toEqual([LATE]);
  });

test("a new connection lets one list go before the pause of an overtaken one, and the count goes on", () => {
  const b = overtaken(3);
  b.judge.connects(b.now);
  b.read();
  hearsChanged(b);
  expect(b.judge.faults).toEqual([]);
  b.now += 19_999;
  send(b);
  expect(b.judge.faults).toEqual([early]);
});

test("the next list may wait for the whole pause of an overtaken one on a new connection too", () => {
  const b = overtaken(3);
  b.judge.connects(b.now);
  b.read();
  b.now += 12_499;
  expect(rests(b)).toEqual([]);
});

test("a stored list ends the row", () => {
  const b = overtaken(3);
  b.now += 10_000;
  const list_seq = (b.host.at?.listSeq ?? 0n) + 1n;
  b.answer(send(b), { status: "stored", list: { ...list, list_seq }, added: [], refused: [] });
  b.host = { ...b.host, at: { logId: "log-1", listSeq: list_seq } };
  hearsChanged(b);
  send(b);
  expect(b.judge.faults).toEqual([]);
});

test("a moment in which no list is wanted ends the row", () => {
  const b = overtaken(3);
  const { changes } = b.host;
  b.host = { ...b.host, changes: [] };
  b.judge.rests(b.seen);
  b.host = { ...b.host, changes };
  b.now += 10_000;
  hearsChanged(b);
  send(b);
  expect(b.judge.faults).toEqual([]);
});

test("a moment in which no list is wanted and the last answer is not saved may end the row or not", () => {
  const b = overtaken(1);
  const list_seq = (b.host.at?.listSeq ?? 0n) + 1n;
  b.answer(send(b), { status: "changed", list: { ...list, list_seq }, context_id: "context" });
  const { changes } = b.host;
  b.host = { ...b.host, changes: [] };
  b.judge.rests(b.seen);
  b.host = { ...b.host, changes, at: { logId: "log-1", listSeq: list_seq } };
  expect(rests(b)).toEqual([]);
  send(b);
  expect(b.judge.faults).toEqual([]);
});
