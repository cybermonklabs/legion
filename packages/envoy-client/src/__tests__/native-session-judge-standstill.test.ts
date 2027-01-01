import { expect, test } from "bun:test";
import {
  Bench,
  copy,
  ID,
  list,
  NOW,
  page,
  read,
  start,
} from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import type { SessionItem } from "../../test/native/session-judge/types";
import { type OrderEvent, play } from "../../test/native/session-orders/events";
import { tells } from "../../test/native/session-orders/host-side";
import { startAt } from "../../test/native/session-orders/starts";
import { World } from "../../test/native/session-orders/world";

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

test("a wait that a page names is a standstill of the reads from that page on where more is known, and not where nothing is", () => {
  const unheard =
    "silence: the reads stand still for two minutes, and the host does not hear of it";
  for (const isMoreKnown of [false, true]) {
    const b = new Bench();
    b.signed();
    if (isMoreKnown) b.judge.live("mailbox-1", 2n, ID(2));
    const call = b.send(read);
    b.now = NOW + 10_000;
    b.copies = [copy(1)];
    b.answer(call, page([copy(1)], "mailbox-1", 170_000));
    b.now = NOW + 129_999;
    b.judge.rests(b.seen);
    expect(b.judge.faults).not.toContain(unheard);
    b.now = NOW + 130_000;
    const told = b.judge.copy();
    told.silent(true, b.seen);
    expect(told.faults.filter((fault) => fault === untold)).toEqual(isMoreKnown ? [] : [untold]);
    b.judge.rests(b.seen);
    expect(b.judge.faults.includes(unheard)).toBe(isMoreKnown);
  }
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

test("a page that ends where its mailbox was read before ends no standstill, over connections and with another mailbox in between", () => {
  for (const stores of [["mailbox-1"], ["mailbox-1", "mailbox-2"]]) {
    const b = new Bench();
    b.signed();
    const all = [1, 2, 3, 4].map((seq) => copy(seq));
    for (const turn of [0, 1, 2, 3, 4, 5]) {
      b.now = NOW + turn * 25_000;
      b.store = stores[turn % stores.length] ?? "mailbox-1";
      if (turn > 0) b.judge.connects(b.now);
      b.copies = all;
      b.answer(b.send(read), { ...page(all.slice(0, 2), b.store), more: true });
      const after = new Map([[SESSION, 2n]]);
      const next = b.send({ verb: "mail", request: { mailbox_id: b.store, after } });
      b.answer(next, { ...page(all.slice(2), b.store), more: true });
      for (const { message_id: messageId } of turn < stores.length ? all : []) {
        b.judge.given({ ...item, messageId }, b.seen);
        b.host = { ...b.host, handled: new Set([...b.host.handled, messageId]) };
      }
      b.send({ verb: "mail", request: { mailbox_id: b.store, after: new Map([[SESSION, 4n]]) } });
    }
    b.now = NOW + (stores.length - 1) * 25_000 + 120_000;
    b.judge.silent(true, b.seen);
    expect(b.judge.faults).not.toContain(untold);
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

test("mail that waits for a save counts as with the host for the five seconds after that save has failed, and no longer", () => {
  const owed: readonly OrderEvent[] = [
    "time passes",
    "list is answered",
    "the rights shrink",
    "the old stay ends, and the session moves on its path",
    "time passes",
    "a connection stands",
  ];
  const before = new World(startAt("a whole list beside an unsaved removal"));
  for (const event of owed) expect([event, play(before, event)]).toEqual([event, true]);
  const since = before.now - 120_000;
  for (const [left, faults] of [
    [1, []],
    [0, [untold]],
  ] as const) {
    const world = new World(before);
    world.late = { ...world.late, save: undefined, againAt: world.now + left };
    tells(world, { kind: "mail-silent", since }, false);
    expect(world.judge.faults).toEqual([...faults]);
  }
});

test("the host has to hear that the mail waits two minutes for its whole list", () => {
  const b = asksForList();
  b.now += 120_000;
  b.judge.rests(b.seen);
  expect(b.judge.faults).toContain(unasked);
});
