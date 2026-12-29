import { expect, test } from "bun:test";
import { copy, known, list, messages, page, Rig, saveAll, STORED } from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

const own = "a".repeat(64);
const other = "b".repeat(64);
const changed = { status: "changed", context_id: other, list: { ...list, list_seq: 2n } };

function running(): Rig {
  const rig = new Rig().event({ kind: "up", context_id: own }).run().answer("list", STORED);
  rig.answer("mail", page());
  saveAll(rig);
  return rig;
}

function competing(rig: Rig): Rig {
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: { ...known(), list_seq: 2n } }).run();
  return rig.answer("list", changed);
}

function refreshes(rig: Rig) {
  return rig.acts.filter((act) => act.kind === "sign-in-again");
}

test("S3 rights R1: every send compares the held list rights, not changed alone", () => {
  const rig = competing(running());
  expect(refreshes(rig)).toHaveLength(1);
  const before = rig.calls("list").length;
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.calls("list")).toHaveLength(before + 1);
  rig.answer("list", { request_id: "ignored", ...changed });
  rig.event({ kind: "changes", changes: [{ id: "x", topic: "T", kind: "follow" }] }).run();
  expect(refreshes(rig)).toHaveLength(2);
});

test("S3 rights R2: fresh sign-in precedes an empty list and the agent change", () => {
  const rig = running().event({ kind: "changes", changes: [{ id: "x", topic: "T", kind: "follow" }] }).run();
  const before = rig.calls("list").length;
  rig.answer("list", changed);
  expect(rig.calls("list")).toHaveLength(before);
  expect(refreshes(rig)).toHaveLength(1);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: [], remove: [], base: { log_id: "l1", list_seq: 2n } } });
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 3n } });
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
});

test("S3 rights R3: an unpaid foreign-rights list stops no read receipt or live copy", () => {
  const rig = competing(running());
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run().word("m1", "handled");
  expect(messages(rig)).toEqual(["m1"]);
  expect(rig.calls("receipt").length).toBeGreaterThan(0);
  const reads = rig.calls("mail").length;
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: { ...known(2n), list_seq: 2n } }).run();
  expect(rig.calls("mail")).toHaveLength(reads + 1);
  rig.advance(700_000);
  expect(refreshes(rig)).toHaveLength(1);
  rig.answer("mail", page([copy(2)]));
  expect(messages(rig)).toEqual(["m1", "m2"]);
});

test("S3 rights R4: start survives changed and refresh until its stored", () => {
  const rig = new Rig().event({ kind: "up", context_id: own }).run().answer("list", changed);
  expect(refreshes(rig)).toHaveLength(1);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 3n } });
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "x", topic: "T", kind: "follow" }] }).run();
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
});

test("S3 rights R5: replaces wanted keeps start through a fresh sign-in", () => {
  const rig = running();
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: { ...known(), replaces_wanted: true } }).run();
  rig.answer("list", changed).event({ kind: "signed-in-again" }).run();
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
});
