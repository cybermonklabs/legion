import { expect, test } from "bun:test";
import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import { hexId } from "../../test/native/hex-id";
import { Bench, copy, ID, NOW, page, read, receipt } from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import { nameOf } from "../../test/native/session-judge/host";
import type { SessionItem } from "../../test/native/session-judge/types";

const waits = "2: what stands before a put-off copy waits with it";
const late = "2: what the host put off does not come again when its 5 seconds are over";
const gap: SessionMailPageGap = {
  gap_id: hexId("gap", 1),
  kind: "lost",
  session: SESSION,
  mailbox_id: "mailbox-1",
  since: NOW,
};
const lost: SessionItem = { kind: "gap", gap };
const item = (n: number): SessionItem => ({
  kind: "unreadable",
  messageId: ID(n),
  reason: { kind: "unreadable" },
});

function gives(b: Bench, one: SessionItem): void {
  b.judge.given(one, b.seen);
  b.host = { ...b.host, open: [...b.host.open, { call: 1, name: nameOf(one), item: one }] };
}

function says(b: Bench, one: SessionItem, word: "done" | "not-now"): void {
  const name = nameOf(one);
  const isGap = one.kind === "gap";
  b.host = { ...b.host, open: b.host.open.filter((other) => other.name !== name) };
  if (word === "done")
    b.host = isGap
      ? { ...b.host, gaps: new Set([...b.host.gaps, name]) }
      : { ...b.host, handled: new Set([...b.host.handled, name]) };
  b.judge.said(name, word, isGap, b.now);
}

function comesLive(n: number): Bench {
  const b = begins();
  b.copies = [copy(n)];
  b.judge.live("mailbox-1", BigInt(n), ID(n));
  b.judge.liveCopy({ mailbox_id: "mailbox-1", copy: copy(n) }, true, b.seen);
  return b;
}

const inMode = (b: Bench): Bench["seen"] => ({
  ...b.seen,
  copies: b.seen.copies.map((one) => ({ ...one, mode: "steer" })),
});

function rests(b: Bench): readonly string[] {
  const own = b.judge.copy();
  own.rests(b.seen);
  return own.faults.filter((fault) => fault.startsWith("2:"));
}

function begins(...copies: readonly number[]): Bench {
  const b = new Bench();
  b.signed();
  b.read(copies.map(copy));
  return b;
}

test("an older copy of the next mailbox goes at once beside a message that was put off", () => {
  const b = begins(2);
  gives(b, item(2));
  says(b, item(2), "not-now");
  b.store = "mailbox-2";
  b.judge.live("mailbox-2", 3n, ID(3));
  b.read([copy(1), copy(2), copy(3)]);
  expect(rests(b)).toEqual([waits]);
  gives(b, item(1));
  expect(rests(b)).toEqual([]);
  b.now += 5_000;
  expect(rests(b)).toEqual([late]);
  gives(b, item(2));
  expect(rests(b)).toEqual([]);
  expect(b.judge.faults).toEqual([]);
});

test("a gap goes at once before a put-off copy of its page, and a put-off gap holds the copies", () => {
  const b = begins(1);
  gives(b, item(1));
  b.judge.connects(b.now);
  b.answer(b.send(read), { ...page([copy(1)]), gaps: [gap] });
  says(b, item(1), "not-now");
  expect(rests(b)).toEqual([waits]);
  gives(b, lost);
  says(b, lost, "not-now");
  expect(rests(b)).toEqual([]);
  b.now += 5_000;
  b.answer(b.send(read), { ...page([copy(1)]), gaps: [gap] });
  expect(rests(b)).toEqual([late]);
  gives(b, lost);
  expect(rests(b)).toEqual([]);
  says(b, lost, "done");
  expect(rests(b)).toEqual([late]);
  gives(b, item(1));
  expect(rests(b)).toEqual([]);
});

test("a put-off gap comes again after its 5 seconds, and may wait for the next page only where the reading begins anew", () => {
  for (const isAnew of [false, true]) {
    const b = begins(1);
    gives(b, item(1));
    if (isAnew) b.judge.connects(b.now);
    b.answer(b.send(read), { ...page([copy(1)]), gaps: [gap] });
    gives(b, lost);
    if (isAnew) says(b, item(1), "not-now");
    else says(b, item(1), "done");
    says(b, lost, "not-now");
    b.now += 5_000;
    expect(rests(b)).toEqual(isAnew ? [] : [late]);
    const memory = b.judge.copy();
    memory.given(lost, b.seen);
    expect(memory.faults).toEqual([]);
    b.answer(b.send(read), { ...page([copy(1)]), gaps: [gap] });
    expect(rests(b)).toEqual([late]);
  }
});

test("a gap may wait behind a put-off copy of an earlier page, and the copies of its own page wait for it", () => {
  const b = begins(1);
  gives(b, item(1));
  says(b, item(1), "not-now");
  b.answer(
    b.send({
      verb: "mail",
      request: { mailbox_id: "mailbox-1", after: new Map([[SESSION, 1n]]) },
    }),
    { ...page([copy(2)]), gaps: [gap] }
  );
  expect(rests(b)).toEqual([]);
  b.now += 5_000;
  gives(b, item(1));
  gives(b, item(2));
  expect(b.judge.faults).toEqual(["2: the host gets a copy before the gap of its page"]);
});

test("an answer to an earlier copy makes the pause no longer", () => {
  const b = begins(1, 2);
  gives(b, item(1));
  gives(b, item(2));
  says(b, item(2), "not-now");
  b.now += 3_000;
  says(b, item(1), "done");
  expect(rests(b)).toEqual([]);
  b.now += 2_000;
  expect(rests(b)).toEqual([late]);
});

test("a put-off copy comes again with the later ones, so it waits for those that are open", () => {
  const b = begins(1, 2);
  gives(b, item(1));
  gives(b, item(2));
  says(b, item(1), "not-now");
  b.now += 5_000;
  expect(rests(b)).toEqual([]);
  says(b, item(2), "not-now");
  expect(rests(b)).toEqual([late]);
});

test("a copy that is put off beside an open gap waits for the gap that came behind it", () => {
  const b = begins(1);
  gives(b, item(1));
  b.answer(
    b.send({
      verb: "mail",
      request: { mailbox_id: "mailbox-1", after: new Map([[SESSION, 1n]]) },
    }),
    { ...page([]), through: new Map([[SESSION, copy(1)]]), gaps: [gap] }
  );
  gives(b, lost);
  says(b, item(1), "not-now");
  b.now += 5_000;
  expect(rests(b)).toEqual([]);
  says(b, lost, "done");
  expect(rests(b)).toEqual([late]);
});

test("a copy from before the connection that is put off comes again by a page alone", () => {
  const b = begins(1);
  gives(b, item(1));
  b.judge.connects(b.now);
  b.read([copy(1)]);
  says(b, item(1), "not-now");
  b.now += 5_000;
  expect(rests(b)).toEqual([]);
  b.read([copy(1)]);
  expect(rests(b)).toEqual([late]);
});

test("a page of a read from before a put-off copy began the reading anew brings no gap", () => {
  const b = begins(1);
  gives(b, item(1));
  b.judge.connects(b.now);
  b.read([copy(1)]);
  const older = b.send({
    verb: "mail",
    request: { mailbox_id: "mailbox-1", after: new Map([[SESSION, 1n]]) },
  });
  says(b, item(1), "not-now");
  b.answer(older, { ...page([copy(1)]), gaps: [gap] });
  expect(rests(b)).toEqual([]);
  b.answer(b.send(read), { ...page([copy(1)]), gaps: [gap] });
  expect(rests(b)).toEqual([waits]);
});

test("a put-off copy that another program of the host has handled holds what stands behind it, and one handled here does not", () => {
  for (const isHere of [false, true]) {
    const b = begins(1, 2);
    gives(b, item(1));
    gives(b, item(2));
    says(b, item(2), "not-now");
    if (!isHere) b.host = { ...b.host, handled: new Set([ID(1)]) };
    b.now += 5_000;
    says(b, item(1), isHere ? "done" : "not-now");
    expect(rests(b)).toEqual(isHere ? [late] : []);
    b.now += 5_000;
    expect(rests(b)).toEqual([late]);
  }
});

test("a put-off gap keeps a live copy from going on, and one that the save of a list has told does not", () => {
  const beyond = "calls: beyond_reading (receipt)";
  for (const isTold of [false, true]) {
    const b = begins(1);
    gives(b, item(1));
    says(b, item(1), "done");
    b.answer(b.send(read), { ...page([copy(1)]), gaps: [gap] });
    gives(b, lost);
    if (isTold)
      b.judge.saved({ answered: [], refused: [], takenOff: [], takenOn: [], gap }, b.host, b.host);
    says(b, lost, "not-now");
    b.judge.liveCopy({ mailbox_id: "mailbox-1", copy: copy(2) }, true, b.seen);
    b.send(receipt(2));
    expect(b.judge.faults.filter((fault) => fault === beyond)).toEqual(isTold ? [] : [beyond]);
  }
});

test("while a read from the start is owed, the page of a read from before a second put-off copy may be dropped, and the next read asks once more which mailbox stands", () => {
  const unasked = "calls: a read asks which mailbox stands, and no other one has been named";
  for (const isPutOff of [false, true]) {
    const b = begins();
    b.store = "mailbox-2";
    b.judge.live("mailbox-2", 1n, ID(1));
    b.read([copy(1)]);
    gives(b, item(1));
    b.judge.connects(b.now);
    b.read([copy(1), copy(2)]);
    gives(b, item(2));
    says(b, item(1), "not-now");
    b.judge.live("mailbox-1", 1n, ID(9));
    const asks = b.send(read);
    if (isPutOff) says(b, item(2), "not-now");
    b.answer(asks, page([copy(1), copy(2)], b.store));
    b.send(read);
    const faults = () => b.judge.faults.filter((fault) => fault === unasked);
    expect(faults()).toEqual(isPutOff ? [] : [unasked]);
    b.answer(b.call, page([copy(1), copy(2)], b.store));
    b.send(read);
    expect(faults()).toContain(unasked);
  }
});

test("the receipt for a message goes at once where it came live in this mailbox, also after a not now in the one before", () => {
  const unsent = "receipts: a place that was never sent does not go at once";
  for (const isPutOff of [false, true]) {
    const b = begins(1);
    gives(b, item(1));
    if (isPutOff) says(b, item(1), "not-now");
    b.store = "mailbox-2";
    b.copies = [];
    b.judge.live("mailbox-2", 0n, ID(9));
    b.read([]);
    b.copies = [copy(1)];
    b.judge.live("mailbox-2", 1n, ID(1));
    b.judge.liveCopy({ mailbox_id: "mailbox-2", copy: copy(1) }, true, b.seen);
    gives(b, item(1));
    says(b, item(1), "done");
    b.judge.rests(b.seen);
    expect(b.judge.faults).toContain(unsent);
  }
});

test("a read goes once more 5 seconds after a second not now that has dropped the one before", () => {
  const b = begins();
  b.store = "mailbox-2";
  b.judge.live("mailbox-2", 1n, ID(1));
  b.read([copy(1)]);
  gives(b, item(1));
  b.judge.connects(b.now);
  b.read([copy(1), copy(2)]);
  gives(b, item(2));
  says(b, item(1), "not-now");
  b.now += 5_000;
  const asks = b.send(read);
  says(b, item(2), "not-now");
  b.answer(asks, page([copy(1), copy(2)], b.store));
  b.now += 4_999;
  expect(rests(b)).not.toContain(late);
  b.now += 1;
  expect(rests(b)).toContain(late);
});

test("a put-off copy that another program of the host has handled comes again, unless it only came live and the host takes its mode no more", () => {
  for (const isLive of [false, true])
    for (const modes of [["steer"], ["btw"]]) {
      const b = isLive ? comesLive(1) : begins(1);
      gives(b, item(1));
      says(b, item(1), "not-now");
      b.host = { ...b.host, handled: new Set([ID(1)]), modes };
      b.now += 5_000;
      const own = b.judge.copy();
      own.rests(inMode(b));
      expect(own.faults).toEqual(isLive && modes.includes("btw") ? [] : [late]);
    }
});

test("NF6: a message in a mode that the host does not take is the library's to refuse where it only came live, and the host's where a page has brought it", () => {
  const toHost = "8: the host gets a message for a mode that it does not take";
  const byLibrary = "8: the library refuses by itself what is for the host to answer";
  for (const isLive of [false, true]) {
    const b = isLive ? comesLive(1) : begins(1);
    b.host = { ...b.host, modes: ["btw"] };
    const [given, refused] = [b.judge.copy(), b.judge.copy()];
    given.given(item(1), inMode(b));
    refused.turnsAway(ID(1), inMode(b));
    expect(given.faults).toEqual(isLive ? [toHost] : []);
    expect(refused.faults).toEqual(isLive ? [] : [byLibrary]);
  }
});
