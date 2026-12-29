import { expect, test } from "bun:test";
import { heartbeatFence, openCalls } from "../native/session";
import { copy, list, page, Rig } from "./native-session.test";
import { ack, currentReceipt, idle } from "./native-session-cases.test";
import { saveAll } from "./native-session-topics.test";
import { known } from "./native-session-step.test";

test("FO10: an older no_list answer keeps the repeat's wait and both answers begin one whole recovery", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "end", topic: "T", kind: "unfollow" }] }).run();
  const older = rig.last("list");
  rig.advance(5000);
  const newer = rig.last("list");
  const count = rig.calls("list").length;
  rig.event({ kind: "answer", call: older.call, answer: { request_id: "older", result: { status: "no_list" } } }).run();
  saveAll(rig);
  expect(rig.calls("list")).toHaveLength(count);
  expect(openCalls(rig.state).has(newer.call)).toBe(true);
  rig.event({ kind: "answer", call: newer.call, answer: { request_id: "newer", result: { status: "no_list" } } }).run();
  saveAll(rig);
  expect(rig.calls("list")).toHaveLength(count + 1);
  expect(rig.last("list").request).toMatchObject({ request: { whole: true } });
});

test("FO9: an ignored older list answer ends its try without clearing the newer wait", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "a", topic: "A", kind: "follow" }] }).run();
  const first = rig.last("list");
  rig.advance(5000);
  const second = rig.last("list");
  rig.event({ kind: "answer", call: first.call, answer: { request_id: "a", result: { status: "stored", list, added: [], refused: [] } } }).run();
  rig.event({ kind: "changes", changes: [{ id: "b", topic: "B", kind: "follow" }] }).run();
  expect(rig.last("list").call).toBe(second.call);
  rig.event({ kind: "answer", call: second.call, answer: { request_id: "b", result: { status: "stored", list, added: [], refused: [] } } }).run();
  expect(openCalls(rig.state).has(first.call)).toBe(false);
  expect(openCalls(rig.state).has(second.call)).toBe(false);
});

test("RC4: an older receipt answer keeps the newer try's wait while another copy collects", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
  rig.word("m1", "handled");
  const older = rig.last("receipt");
  rig.advance(5000);
  const newer = rig.last("receipt");
  rig.word("m2", "handled");
  const count = rig.calls("receipt").length;
  const result = { mailbox_id: "m1", log_id: "l1", places: currentReceipt(rig).places };
  rig.event({ kind: "answer", call: older.call, answer: { request_id: "older", result } }).run();
  expect(rig.calls("receipt")).toHaveLength(count);
  expect(openCalls(rig.state).has(newer.call)).toBe(true);
  ack(rig);
  expect(rig.calls("receipt")).toHaveLength(count + 1);
  expect(currentReceipt(rig).places.values().next().value?.seq).toBe(2n);
});

test("LV12: a stale page of the new mailbox still names the wait before its reset read", () => {
  const rig = new Rig().start();
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known() }).run();
  const older = rig.last("mail");
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m2", copy: copy(1) } }).run();
  const count = rig.calls("mail").length;
  rig.event({ kind: "answer", call: older.call, answer: { request_id: "older", result: page([], 0n, { mailbox_id: "m2", retry_after_ms: 2000 }) } }).run();
  expect(rig.calls("mail")).toHaveLength(count);
  rig.advance(1999);
  expect(rig.calls("mail")).toHaveLength(count);
  rig.advance(2000);
  expect(rig.calls("mail")).toHaveLength(count + 1);
});

test("RD11: an older page counts without freeing the repeat's wait for another page", () => {
  const rig = new Rig().start();
  const older = rig.last("mail");
  rig.advance(5000);
  const newer = rig.last("mail");
  const result = page([copy(1), copy(2)], 2n, { more: true });
  rig.event({ kind: "answer", call: older.call, answer: { request_id: "older", result } }).run();
  expect(rig.state.mailbox.number.seq).toBe(2n);
  expect(rig.calls("mail")).toHaveLength(2);
  expect(openCalls(rig.state).has(newer.call)).toBe(true);
  rig.event({ kind: "answer", call: newer.call, answer: { request_id: "newer", result } }).run();
  expect(rig.calls("mail")).toHaveLength(3);
});
