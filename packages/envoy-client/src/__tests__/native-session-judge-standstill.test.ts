import { expect, test } from "bun:test";
import { Bench, copy, ID, list, NOW, start } from "../../test/native/session-judge/cases";
import type { SessionItem } from "../../test/native/session-judge/types";

const untold =
  "silence: the host hears of a standstill, and nothing has stood still for two minutes";

function putOff(b: Bench): void {
  b.host = { ...b.host, open: [] };
  b.judge.said(ID(1), "not-now", false, b.now);
}

const item: SessionItem = {
  kind: "unreadable",
  messageId: ID(1),
  reason: { kind: "unreadable" },
};

function givesFirst(b: Bench): void {
  b.judge.given(item, b.seen);
  b.host = { ...b.host, open: [{ call: 1, name: ID(1), item }] };
}

test("a message that the host has put off twice stands still since its first call", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  givesFirst(b);
  putOff(b);
  b.now = NOW + 60_000;
  givesFirst(b);
  putOff(b);
  b.now = NOW + 120_000;
  b.judge.silent(true, b.seen);
  expect(b.judge.faults).toEqual([]);
});

test("a message that the host has taken is no standstill", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  givesFirst(b);
  b.host = { ...b.host, open: [] };
  b.judge.said(ID(1), "done", false, b.now);
  b.now = NOW + 120_000;
  b.judge.silent(true, b.seen);
  expect(b.judge.faults).toEqual([untold]);
});

test("a sign-in that hears `no_list` may stand still since the try before it, and one that hears `changed` may not", () => {
  const changed = { status: "changed", list: { ...list, list_seq: 2n } } as const;
  for (const answer of [{ status: "no_list", last_write: null } as const, changed]) {
    const b = new Bench();
    b.signed();
    b.read([]);
    b.judge.newRights();
    const first = b.send(start);
    b.judge.rests(b.seen);
    b.now = NOW + 60_000;
    b.answer(first, answer);
    b.now = NOW + 120_000;
    b.judge.silent(true, b.seen);
    expect(b.judge.faults.includes(untold)).toBe(answer === changed);
  }
});

const unasked =
  "silence: the mail waits two minutes for the host's whole list, and the host does not hear of it";

function asksForList(): Bench {
  const b = new Bench();
  b.judge.connects(b.now);
  b.answer(b.send(start), { status: "no_list", last_write: null });
  b.judge.asked();
  b.judge.rests(b.seen);
  return b;
}

test("mail that waits two minutes for the host's whole list is a standstill, and no sooner", () => {
  const soon = asksForList();
  soon.now += 119_999;
  soon.judge.silent(true, soon.seen, true, true);
  expect(soon.judge.faults).toEqual([untold]);
  const due = asksForList();
  due.now += 120_000;
  due.judge.silent(true, due.seen, true, true);
  due.judge.rests(due.seen);
  expect(due.judge.faults).toEqual([]);
});

test("the host has to hear that the mail waits two minutes for its whole list", () => {
  const b = asksForList();
  b.now += 120_000;
  b.judge.rests(b.seen);
  expect(b.judge.faults).toContain(unasked);
});
