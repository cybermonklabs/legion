import { expect, test } from "bun:test";
import {
  ack,
  comes,
  copy,
  idle,
  known,
  list,
  messages,
  page,
  type Rig,
  reconnect,
  STORED,
  saveAll,
} from "../../test/native/session-bench";
import { heartbeatFence, type SessionEvent } from "../native/session";

const answers = (rig: Rig, call: number, answer: object): Rig =>
  rig
    .event({ kind: "answer", call, answer: { request_id: `${call}`, ...answer } } as SessionEvent)
    .run();
const saysNoList = (rig: Rig, call: number): Rig =>
  answers(rig, call, { refusal: { code: "no_list" } });
const hears = (rig: Rig, newest: bigint): Rig =>
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(newest) })
    .run();
const reads = (rig: Rig): number => rig.calls("mail").length;

function bothOut(tries: number): Rig {
  const rig = hears(idle(), 1n);
  for (const at of [5_000, 15_000, 35_000].slice(0, tries - 1)) rig.advance(at);
  expect(reads(rig)).toBe(1 + tries);
  return rig.event({ kind: "changes", changes: [{ id: "a", topic: "A", kind: "follow" }] }).run();
}

function signsIn(rig: Rig): void {
  saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { whole: true } });
  const list_seq = 2n;
  rig.answer("list", { ...STORED, list: { ...list, list_id: "list2", list_seq } });
  saveAll(rig);
  if (rig.state.attempts.some((one) => one.kind === "list" && one.list.start))
    rig.answer("list", { ...STORED, list: { ...list, list_id: "list2", list_seq: 3n } });
  saveAll(rig);
}

for (const tries of [1, 4])
  test(`rule 3: one read goes at once after the sign-in of a recovery, also where the read before it heard no_list after the list did, try ${tries}`, () => {
    const rig = bothOut(tries);
    const count = reads(rig);
    const read = rig.last("mail").call;
    rig.answer("list", { status: "no_list", last_write: null });
    saysNoList(rig, read);
    signsIn(rig);
    expect(reads(rig)).toBe(count + 1);
  });

test("rule 11: a whole list that is out when a read hears no_list answers that too, and no further sign-in goes", () => {
  const rig = bothOut(1);
  const read = rig.last("mail").call;
  saveAll(rig.answer("list", { status: "no_list", last_write: null }));
  saysNoList(rig, read);
  const sent = rig.calls("list").length;
  saveAll(rig.answer("list", { ...STORED, list: { ...list, list_id: "list2", list_seq: 2n } }));
  const next = rig.calls("list").slice(sent);
  expect(next).toMatchObject([{ request: { request: { start: false, add: ["A"] } } }]);
});

test("rule 7: a change goes again at once after the whole list that its no_list asked for, also where a read has heard no_list as well", () => {
  const rig = bothOut(1);
  const read = rig.last("mail").call;
  rig.answer("list", { status: "no_list", last_write: null });
  saysNoList(rig, read);
  const { now } = rig;
  signsIn(rig);
  expect(rig.now).toBe(now);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, add: ["A"] },
  });
});

function signsInAgain(rig: Rig): void {
  expect(rig.last("list").request).toMatchObject({ request: { start: true, whole: false } });
  saveAll(rig.answer("list", STORED));
}

test("rule 11: tries without an answer lengthen no pause after a read's no_list, and only the next no_list does", () => {
  const rig = hears(idle(), 1n);
  for (const at of [5_000, 15_000]) rig.advance(at);
  let sent = reads(rig);
  for (const ms of [5_000, 10_000, 20_000, 30_000, 30_000]) {
    saysNoList(rig, rig.last("mail").call);
    signsInAgain(rig);
    const from = rig.now;
    expect(reads(rig.advance(from + ms - 1))).toBe(sent);
    sent += 1;
    expect(reads(rig.advance(from + ms))).toBe(sent);
  }
  saysNoList(rig, rig.last("mail").call);
  signsInAgain(rig);
  expect(reads(reconnect(rig).answer("list", STORED))).toBe(sent + 1);
  saysNoList(rig, rig.last("mail").call);
  signsInAgain(rig);
  expect(reads(rig.advance(rig.now + 5_000))).toBe(sent + 2);
});

test("rule 11: the pauses of a read that hears no_list grow also where the host puts a message off meanwhile", () => {
  const rig = reconnect(comes(idle(), copy(1)));
  saysNoList(rig, rig.last("mail").call);
  signsInAgain(rig);
  const read = rig.advance(rig.now + 5_000).last("mail").call;
  const sent = reads(rig.word("m1", "not-now"));
  saysNoList(rig, read);
  signsInAgain(rig);
  const { now } = rig;
  expect(reads(rig.advance(now + 9_999))).toBe(sent);
  expect(reads(rig.advance(now + 10_000))).toBe(sent + 1);
});

test("rule 13: a sign-in is owed from a read's no_list on, also where the host has put a message off since and a newer read is out", () => {
  const rig = reconnect(comes(idle(), copy(1)));
  const older = rig.last("mail").call;
  const newer = rig.advance(rig.now + 5_000).last("mail").call;
  expect(newer).toBeGreaterThan(older);
  const lists = rig.calls("list").length;
  saysNoList(rig.word("m1", "not-now"), older);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  signsInAgain(rig);
});

test("rule 11: a wait that the service has named outlives a read's no_list", () => {
  const rig = hears(idle(), 1n);
  const older = rig.last("mail").call;
  rig.advance(5_000);
  const refusal = { code: "unavailable", retry_after_ms: 60_000 };
  answers(rig, older, { refusal });
  const sent = reads(rig);
  saysNoList(rig, rig.last("mail").call);
  signsInAgain(rig);
  expect(reads(rig.advance(64_999))).toBe(sent);
  expect(reads(rig.advance(65_000))).toBe(sent + 1);
});

test("rule 9: from the no_list of a read on, the page of an older try is dropped whole, also after the sign-in", () => {
  const rig = hears(idle(), 1n);
  const older = rig.last("mail").call;
  rig.advance(5_000);
  const newer = rig.last("mail").call;
  expect(newer).toBeGreaterThan(older);
  const receipts = rig.calls("receipt").length;
  saysNoList(rig, newer);
  expect(rig.last("list").request).toMatchObject({ request: { start: true } });
  rig.answer("list", STORED);
  answers(rig, older, { result: page([copy(1)]) });
  expect(messages(rig)).toEqual([]);
  expect(rig.calls("receipt")).toHaveLength(receipts);
  rig.advance(30_000);
  expect(rig.last("mail").call).toBeGreaterThan(newer);
  rig.answer("mail", page([copy(1)]));
  expect(messages(rig)).toEqual(["m1"]);
});

test("rule 14: the end waits for no page where an answered receipt has passed all that the host has handled", () => {
  const rig = hears(idle(), 1n).answer("mail", page([copy(1)]));
  hears(rig, 2n);
  rig.word("m1", "handled");
  ack(rig);
  reconnect(rig);
  rig.event({ kind: "end", withinMs: 10_000 }).run();
  expect(rig.acts.filter(({ kind }) => kind === "end-presence")).toHaveLength(1);
});

test("rule 11: a read that hears no_list the third time in a row waits its 20 seconds, where the list has heard it before it", () => {
  const rig = hears(idle(), 1n);
  for (const pause of [5_000, 10_000]) {
    const { now } = rig;
    saysNoList(rig, rig.last("mail").call);
    signsInAgain(rig);
    rig.advance(now + pause);
  }
  const read = rig.last("mail").call;
  const count = reads(rig);
  rig.event({ kind: "changes", changes: [{ id: "a", topic: "A", kind: "follow" }] }).run();
  rig.answer("list", { status: "no_list", last_write: null });
  signsIn(rig);
  const { now } = rig;
  saysNoList(rig, read);
  for (let list_seq = 9n; rig.state.attempts.some(({ kind }) => kind === "list"); list_seq += 1n)
    saveAll(rig.answer("list", { ...STORED, list: { ...list, list_seq } }));
  rig.advance(now + 19_999);
  expect(reads(rig)).toBe(count);
  rig.advance(now + 20_000);
  expect(reads(rig)).toBe(count + 1);
});

test("rule 11: the page of a read from before the list was lost ends no pause of the recovery's own read", () => {
  const rig = bothOut(1);
  const older = rig.last("mail").call;
  rig.answer("list", { status: "no_list", last_write: null });
  signsIn(rig);
  const { call } = rig.advance(5_000).last("mail");
  expect(call).toBeGreaterThan(older);
  answers(rig, call, { refusal: { code: "other_mailbox", mailbox_id: "m1" } });
  const count = reads(rig);
  answers(rig, older, { result: page([], 1n) });
  expect(reads(rig.advance(14_999))).toBe(count);
  expect(reads(rig.advance(15_000))).toBe(count + 1);
});
