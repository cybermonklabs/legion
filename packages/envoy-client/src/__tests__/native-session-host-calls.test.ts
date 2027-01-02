import { expect, test } from "bun:test";
import {
  ack,
  beat,
  comes,
  copy,
  currentReceipt,
  gap,
  giveGap,
  idle,
  known,
  list,
  messages,
  moves,
  page,
  Rig,
  reconnect,
  saveAll,
  session,
} from "../../test/native/session-bench";
import { heartbeatMail } from "../native/session";

const both = () => page([copy(1), copy(2)]);
const gaps = (rig: Rig) => rig.given().filter(({ item }) => item.kind === "gap").length;
const calls = (rig: Rig) => rig.given().map(({ call }) => call);
const fail = (rig: Rig, call: number | undefined) =>
  rig.event({ kind: "failure", call: call ?? 0, error: `call ${call}` }).run();
const failed = (rig: Rig) => rig.acts.flatMap((act) => (act.kind === "failed" ? [act.error] : []));
const silentSince = (rig: Rig) =>
  rig.acts.flatMap((act) =>
    act.kind === "tell" && act.notice.kind === "mail-silent" ? [act.notice.since] : []
  );

test("rule 3: a copy that was put off comes again only once nothing behind it is open", () => {
  const rig = new Rig().start().answer("mail", both()).word("m1", "not-now").advance(7_000);
  expect(messages(rig)).toEqual(["m1", "m2"]);
  rig.word("m2", "handled");
  expect(messages(rig)).toEqual(["m1", "m2", "m1"]);
});

test("rule 3: a copy that is read again after its five seconds waits no longer for a later answer to another one", () => {
  const rig = new Rig().start().answer("mail", both());
  reconnect(rig).answer("mail", both()).word("m2", "not-now");
  rig.advance(4_000).word("m1", "handled");
  rig.advance(5_000).answer("mail", both());
  expect(messages(rig)).toEqual(["m1", "m2", "m2"]);
});

test("rule 3: once an older copy is put off, a new one that is put off too does not come from memory", () => {
  const rig = new Rig().start().answer("mail", page([copy(2)]));
  reconnect(rig).answer("mail", both());
  expect(messages(rig)).toEqual(["m2", "m1"]);
  rig.word("m2", "not-now").word("m1", "not-now").advance(10_000);
  expect(messages(rig)).toEqual(["m2", "m1"]);
  rig.answer("mail", both());
  expect(messages(rig)).toEqual(["m2", "m1", "m1", "m2"]);
});

test("LV12: an open copy of the mailbox before holds back no put-off copy of the new one", () => {
  const rig = new Rig().start().answer("mail", page([copy(41)], 41n));
  const mail = copy(1, { message_id: "n1" });
  moves(rig, page([mail], 1n, { mailbox_id: "m2" }))
    .word("n1", "not-now")
    .advance(5_000);
  expect(messages(rig)).toEqual(["m41", "n1", "n1"]);
});

test("LV12: a put-off copy of the mailbox before that comes again after its five seconds is given at once, whatever is open behind it", () => {
  const rig = new Rig().start().answer("mail", page([copy(41)], 41n));
  const mail = copy(5, { message_id: "n5" });
  moves(rig, page([mail], 5n, { mailbox_id: "m2" }));
  rig.word("m41", "not-now").advance(5_000);
  reconnect(rig);
  rig.answer("mail", page([copy(3, { message_id: "m41" }), mail], 5n, { mailbox_id: "m2" }));
  expect(messages(rig)).toEqual(["m41", "n5", "m41"]);
});

test("LV12: after a copy of the mailbox before has left, the next call and its answer count", () => {
  const rig = new Rig().start().answer("mail", page([copy(41)], 41n));
  moves(rig, page([], 0n, { mailbox_id: "m2" }));
  ack(rig).word("m41", "not-now");
  comes(rig, copy(1, { message_id: "n1" }), "m2").word("n1", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
});

test("rule 9: new capabilities leave a gap that waits as it is", () => {
  const rig = new Rig(1).start().answer("mail", page([], 0n, { gaps: [gap(1), gap(2)] }));
  expect(gaps(rig)).toBe(1);
  rig.event({ kind: "capabilities", capabilities: [] }).run();
  giveGap(rig, "handled");
  expect(gaps(rig)).toBe(2);
});

test("rule 5: a gap that waits over a break is given after the first page, not before", () => {
  const rig = new Rig(1).start().answer("mail", page([], 0n, { gaps: [gap(1), gap(2)] }));
  reconnect(rig);
  giveGap(rig, "handled");
  expect(gaps(rig)).toBe(1);
  rig.answer("mail", page([], 0n, { gaps: [gap(2)] }));
  expect(gaps(rig)).toBe(2);
});

test("rule 9: a saved gap asks for no read while its receipt is out", () => {
  const rig = new Rig().start().answer("mail", page([], 0n, { gaps: [gap()] }));
  giveGap(rig, "handled");
  const count = rig.calls("mail").length;
  beat(rig, { ...known(), gaps: true });
  expect(rig.calls("mail")).toHaveLength(count);
});

test("R10: a host that will not have the word about an unreadable copy gets it again after five seconds", () => {
  const bad = copy(1, { kind: "unreadable", word: "message", fault: "publisher" });
  const rig = new Rig().start().answer("mail", page([bad]));
  const [call] = calls(rig);
  rig.event({ kind: "word", call: call ?? 0, word: "never" }).advance(4_999);
  expect([rig.given().length, rig.calls("refuse").length]).toEqual([1, 0]);
  rig.advance(5_000);
  expect(rig.given().map(({ item }) => item.kind)).toEqual(["unreadable", "unreadable"]);
});

test("HB6: at_host does not fall with a copy that comes to light below it", () => {
  const rig = new Rig().start().answer("mail", page([copy(5)]));
  reconnect(rig).answer("mail", page([copy(1), copy(5)]));
  expect(messages(rig)).toEqual(["m5", "m1"]);
  expect(heartbeatMail(rig.state)).toEqual({ mailbox_id: "m1", at_host: new Map([[session, 5n]]) });
});

test("HB6: before the host has a copy, a heartbeat names none", () => {
  expect(heartbeatMail(new Rig().start().state)).toEqual({});
  expect(heartbeatMail(idle().state)).toEqual({});
});

test("section 2: a give stands alone in its step, and none comes in a step that starts the program", () => {
  const rig = new Rig().start();
  saveAll(rig);
  const { call } = rig.last("mail");
  rig.event({ kind: "answer", call, answer: { request_id: "x", result: both() } });
  rig.event({ kind: "changes", changes: [{ id: "T", topic: "T", kind: "follow" }] });
  const steps: string[][] = [];
  for (let n = 0; n < 4; n++) {
    const count = rig.acts.length;
    rig.event({ kind: "time" });
    steps.push(rig.acts.slice(count).map(({ kind }) => kind));
  }
  expect(steps).toEqual([["call"], ["give"], ["give"], []]);

  const other = new Rig().start();
  saveAll(other);
  const read = other.last("mail");
  other.event({ kind: "answer", call: read.call, answer: { request_id: "x", result: both() } });
  other.event({ kind: "time", isStarting: true });
  expect(messages(other)).toEqual([]);
  other.event({ kind: "time" });
  expect(messages(other)).toEqual(["m1"]);
});

test("H2: each message whose call fails is told once", () => {
  const rig = new Rig().start().answer("mail", both());
  const [first, second] = calls(rig);
  fail(fail(rig, first), second);
  expect(failed(rig)).toEqual([`call ${first}`, `call ${second}`]);
  rig.advance(5_000);
  const [, , third, fourth] = calls(rig);
  fail(fail(rig, third), fourth);
  expect(messages(rig)).toEqual(["m1", "m2", "m1", "m2"]);
  expect(failed(rig)).toEqual([`call ${first}`, `call ${second}`]);
});

test("rule 12: the host hears of a call of its own that stands, also while another copy waits behind it", () => {
  const rig = new Rig(1).start().answer("mail", both());
  rig.advance(119_999);
  expect(silentSince(rig)).toEqual([]);
  rig.advance(120_000);
  expect(silentSince(rig)).toEqual([0]);
});

test("rule 9: a host that could not name its topics is asked once more, five seconds later", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: "follow" }] }).run();
  rig.answer("list", { status: "changed", context_id: "c", list: { ...list, list_seq: 0n } });
  const asked = () => rig.acts.filter(({ kind }) => kind === "whole").length;
  expect(asked()).toBe(1);
  rig.advance(1_000).event({ kind: "whole-failed" }).advance(5_999);
  expect(asked()).toBe(1);
  rig.advance(6_000);
  expect(asked()).toBe(2);
  rig.advance(60_000);
  expect(asked()).toBe(2);
});
