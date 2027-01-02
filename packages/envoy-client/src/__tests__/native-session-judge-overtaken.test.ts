import { expect, test } from "bun:test";
import { Bench, list, start } from "../../test/native/session-judge/cases";
import { deferredAfter } from "../../test/native/session-judge/deferral";
import { LATE } from "../../test/native/session-judge/overtaken";
import type { SessionRequest } from "../../test/native/session-judge/types";

const early = "calls: a list that another program has overtaken again goes before its pause";

const follow = (seq: bigint) => ({
  start: false as const,
  whole: false as const,
  new_session: false as const,
  base: { log_id: "log-1", list_seq: seq, write: list.write },
  add: ["T"],
  remove: [],
  saved: [],
});

const change = (seq: bigint): SessionRequest => ({ verb: "list", request: follow(seq) });

const send = (b: Bench): number => b.send(change(b.host.at?.listSeq ?? 0n));

function rests(b: Bench): readonly string[] {
  b.judge.rests(b.seen);
  return b.judge.faults;
}

function hearsChanged(b: Bench, call = send(b)): void {
  const list_seq = (b.host.at?.listSeq ?? 0n) + 1n;
  b.answer(call, { status: "changed", list: { ...list, list_seq }, context_id: "context" });
  const at = { logId: "log-1", listSeq: list_seq, write: list.write };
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
    at: { logId: "log-1", listSeq: 1n, write: list.write },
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

test("the first retry of an overtaken list may wait for all of a wait that the service has named", () => {
  const b = overtaken(0);
  const older = send(b);
  b.now += 12_500;
  const newer = send(b);
  b.refuse(older, "unavailable", 4_000);
  hearsChanged(b, newer);
  b.now += 4_999;
  expect(rests(b)).toEqual([]);
  b.now += 1;
  expect(rests(b)).toEqual([LATE]);
});

test("a topic that has to wait goes no sooner than its time, and at most a quarter later", () => {
  const later = { topics: ["T"], retry_after_ms: 4_000 };
  expect(deferredAfter(new Map(), follow(1n), later, 1_000).get("T")).toEqual({
    from: 5_000,
    until: 6_000,
    isOver: false,
  });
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

test("a question that hears changed counts in no row, and the list after it goes again at once the first time", () => {
  const b = overtaken(0);
  const { changes } = b.host;
  b.host = { ...b.host, changes: [] };
  const question = b.send({
    verb: "list",
    request: { ...follow(b.host.at?.listSeq ?? 0n), add: [] },
  });
  b.host = { ...b.host, changes };
  hearsChanged(b, question);
  hearsChanged(b);
  hearsChanged(b);
  expect(b.judge.faults).toEqual([]);
  send(b);
  expect(b.judge.faults).toEqual([early]);
});

test("a list for rights that no list has stored counts in the row like a change, though it names no topic", () => {
  for (const isStored of [false, true]) {
    const b = overtaken(0);
    b.host = { ...b.host, changes: [] };
    if (!isStored) {
      b.judge.newRights();
      b.judge.connects(b.now);
    }
    const states = () =>
      b.send({ verb: "list", request: { ...follow(b.host.at?.listSeq ?? 0n), add: [] } });
    hearsChanged(b, states());
    hearsChanged(b, states());
    expect(b.judge.faults).not.toContain(early);
    states();
    expect(b.judge.faults.includes(early)).toBe(!isStored);
  }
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
  b.host = { ...b.host, at: { logId: "log-1", listSeq: list_seq, write: list.write } };
  hearsChanged(b);
  send(b);
  expect(b.judge.faults).toEqual([]);
});

function afterSlowSave(second: (b: Bench) => { readonly whole?: true } = () => ({})): Bench {
  const b = overtaken(0);
  const wish = ["T", "U", "V"];
  const changes = wish.map((topic) => ({ id: topic, topic, kind: "follow" as const }));
  b.host = { ...b.host, wish: new Set(wish), changes };
  const sends = (topic: string, { whole }: { readonly whole?: true } = {}): number => {
    const request = { ...follow(b.host.at?.listSeq ?? 0n), add: [topic] };
    const last = { last_write: list.write, came_by: null };
    return b.send({ verb: "list", request: whole ? { ...request, ...last, whole } : request });
  };
  const hearsStored = (topic: string, saveMs: number, how?: { readonly whole?: true }): void => {
    const list_seq = (b.host.at?.listSeq ?? 0n) + 1n;
    const topics = [...b.host.topics, topic];
    const stored = { ...list, list_seq, topics };
    b.answer(sends(topic, how), { status: "stored", list: stored, added: [topic], refused: [] });
    b.now += saveMs;
    const at = { logId: "log-1", listSeq: list_seq, write: list.write };
    const left = b.host.changes.filter(({ id }) => id !== topic);
    const after = { ...b.host, at, topics, changes: left };
    const news = { answered: [topic], refused: [], takenOff: [], takenOn: [] };
    b.judge.saved({ ...news, list: { topics, leavesOut: [], at } }, b.host, after);
    b.host = after;
  };
  hearsStored("T", 5_000);
  hearsStored("U", 0, second(b));
  hearsChanged(b, sends("V"));
  return b;
}

test("a slow save before a list for a new topic makes no later pause of its row longer", () => {
  const b = afterSlowSave();
  b.now += 6_249;
  expect(rests(b)).toEqual([]);
  b.now += 1;
  expect(rests(b)).toEqual([LATE]);
});

test("a list that a pause may have held before the third answer makes the next pause longer", () => {
  const named = (b: Bench) => {
    b.judge.named(b.host);
    return {};
  };
  for (const second of [named, () => ({ whole: true as const })]) {
    const b = afterSlowSave(second);
    b.now += 12_499;
    expect(rests(b)).not.toContain(LATE);
    b.now += 1;
    expect(rests(b)).toContain(LATE);
  }
});

test("a sign-in that is owed after a stored list and its save waits for the pause of its row, and is a fault when it never goes", () => {
  const OWED = "follows: a sign-in that is owed does not go at once";
  const b = overtaken(1);
  const list_seq = (b.host.at?.listSeq ?? 0n) + 1n;
  const later = { topics: ["T"], retry_after_ms: 60_000 };
  const stored = { ...list, list_seq };
  b.answer(send(b), { status: "stored", list: stored, added: [], refused: [], later });
  const at = { logId: "log-1", listSeq: list_seq, write: list.write };
  const after = { ...b.host, at };
  const news = { answered: [], refused: [], takenOff: [], takenOn: [] };
  b.judge.saved({ ...news, list: { topics: [], leavesOut: [], at } }, b.host, after);
  b.host = after;
  b.judge.beaten({
    state: "known",
    mailbox_id: "mailbox-1",
    log_id: "log-2",
    list_seq,
    list_write: list.write,
    list_read: true,
    newest: new Map(),
    taken_off: new Map(),
    gaps: false,
    given_again: false,
    replaces_wanted: false,
  });
  if (start.verb !== "list") throw new Error("no list");
  const base = { log_id: "log-1", list_seq, write: list.write };
  hearsChanged(b, b.send({ verb: "list", request: { ...start.request, base } }));
  b.now += 6_249;
  expect(rests(b)).toEqual([]);
  b.now += 1;
  expect(rests(b)).toContain(OWED);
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
  b.host = { ...b.host, changes, at: { logId: "log-1", listSeq: list_seq, write: list.write } };
  expect(rests(b)).toEqual([]);
  send(b);
  expect(b.judge.faults).toEqual([]);
});

test("a whole list that is stored ends no wait of its topics, and what the host asks for then may go at once or wait it out", () => {
  const later = { topics: ["T"], retry_after_ms: 4_000 };
  const waiting = deferredAfter(new Map(), follow(1n), later, 1_000);
  const wait = { from: 5_000, until: 6_000, isOver: true };
  expect(deferredAfter(waiting, { ...follow(1n), whole: true }, undefined, 2_000).get("T")).toEqual(
    wait
  );
  expect(deferredAfter(waiting, follow(1n), undefined, 5_000).has("T")).toBe(false);
});
