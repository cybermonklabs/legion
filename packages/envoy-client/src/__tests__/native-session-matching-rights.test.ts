import { expect, test } from "bun:test";
import { copy, list, messages, STORED, saveAll } from "../../test/native/session-bench";
import {
  changed,
  hear,
  own,
  running,
  signIns,
  stored,
  third,
  wish,
} from "../../test/native/session-rights-bench";

const HOUR = 3_600_000;

test("LO13.2: new rights that hear of a list under these very rights are stored on it all the same, before a read", () => {
  const rig = running();
  const next = { ...own, context_id: third };
  rig.event({ kind: "rights", under: next }).event({ kind: "up", under: next }).run();
  const lists = rig.calls("list").length;
  const reads = rig.calls("mail").length;
  rig.answer("list", changed(2n, third));
  saveAll(rig);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 2n }, add: [], remove: [], saved: [] },
  });
  expect(rig.calls("mail")).toHaveLength(reads);
  rig.answer("list", stored(3n));
  saveAll(rig);
  expect(rig.calls("mail")).toHaveLength(reads + 1);
  hear(rig.advance(HOUR), 3n);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(signIns(rig)).toBe(0);
});

test("LO13.4: an own change that hears changed goes once more on the answered list, and only its own answer ends it", () => {
  const rig = running().event(wish).run();
  const lists = rig.calls("list").length;
  rig.answer("list", changed(2n, own.context_id));
  saveAll(rig);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 2n }, add: ["T"], remove: [] },
  });
  hear(rig, 7n);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.state.follows.changes.size).toBe(1);
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 8n, topics: ["T"] } });
  saveAll(rig);
  expect(rig.state.follows.changes.size).toBe(0);
  hear(rig.advance(HOUR), 8n);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(signIns(rig)).toBe(0);
});

test("LO13.6: a query that is stored under another log needs no sign-in for that log", () => {
  const rig = hear(running(), 2n);
  const lists = rig.calls("list").length;
  const reads = rig.calls("mail").length;
  rig.answer("list", { ...STORED, list: { ...list, log_id: "l2", list_seq: 1n } });
  saveAll(rig);
  const live = { mailbox_id: "m1", copy: copy(1, { log_id: "l2", list_seq: 1n }) };
  rig.event({ kind: "live", own: true, live }).run();
  expect(messages(rig)).toEqual(["m1"]);
  hear(rig.advance(HOUR), 1n, { log_id: "l2" });
  expect(rig.calls("list")).toHaveLength(lists);
  expect(rig.calls("mail")).toHaveLength(reads);
  expect(signIns(rig)).toBe(0);
});
