import { expect, test } from "bun:test";
import {
  copy,
  known,
  list,
  messages,
  page,
  Rig,
  STORED,
  saveAll,
  session,
  under,
  withOptions,
  zero,
} from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

const own = { ...under, context_id: "a".repeat(64) };
const other = "b".repeat(64);
const changed = { status: "changed", context_id: other, list: { ...list, list_seq: 2n } };
const stored = (seq: bigint) => ({ ...STORED, list: { ...list, list_seq: seq } });
const wish = { kind: "changes", changes: [{ id: "x", topic: "T", kind: "follow" }] } as const;

function running(): Rig {
  const rig = new Rig().event({ kind: "up", under: own }).run().answer("list", STORED);
  rig.answer("mail", page());
  rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places: new Map([[session, zero]]) });
  saveAll(rig);
  return rig;
}

function hear(rig: Rig, list_seq: bigint, rest = {}): Rig {
  const mail = { ...known(), list_seq, ...rest };
  return rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail }).run();
}

function competing(rig: Rig): Rig {
  return hear(rig, 2n).answer("list", changed);
}

function signIns(rig: Rig): number {
  return rig.acts.filter((act) => act.kind === "sign-in-again").length;
}

test("S3 rights R1: every send compares the held list rights, not changed alone", () => {
  const rig = competing(running());
  expect(signIns(rig)).toBe(1);
  const before = rig.calls("list").length;
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.calls("list")).toHaveLength(before + 1);
  rig.answer("list", { ...changed, list: { ...list, list_seq: 4n } });
  rig.event(wish).run();
  expect(signIns(rig)).toBe(2);
});

test("S3 rights R2: fresh sign-in precedes an empty list and the agent change", () => {
  const rig = running().event(wish).run();
  const before = rig.calls("list").length;
  rig.answer("list", changed);
  expect(rig.calls("list")).toHaveLength(before);
  expect(signIns(rig)).toBe(1);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, add: [], remove: [], base: { log_id: "l1", list_seq: 2n } },
  });
  rig.answer("list", stored(3n));
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
});

test("S3 rights R3: an unpaid foreign-rights list stops no read receipt or live copy", () => {
  const rig = competing(running());
  const receipts = rig.calls("receipt").length;
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(messages(rig)).toEqual(["m1"]);
  rig.word("m1", "handled");
  expect(rig.calls("receipt")).toHaveLength(receipts + 1);
  const reads = rig.calls("mail").length;
  hear(rig, 2n, { newest: known(2n).newest });
  expect(rig.calls("mail")).toHaveLength(reads + 1);
  rig.advance(700_000);
  expect(signIns(rig)).toBe(1);
  rig.answer("mail", page([copy(2)]));
  expect(messages(rig)).toEqual(["m1", "m2"]);
});

test("S3 rights R4: start survives changed and refresh until its stored", () => {
  const rig = new Rig().event({ kind: "up", under: own }).run().answer("list", changed);
  expect(signIns(rig)).toBe(1);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
  rig.answer("list", stored(3n));
  saveAll(rig);
  rig.event(wish).run();
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
});

test("S3 rights R5: replaces wanted keeps start through a fresh sign-in", () => {
  const rig = running();
  const before = rig.calls("list").length;
  hear(rig, 1n, { replaces_wanted: true });
  expect(rig.calls("list")).toHaveLength(before + 1);
  rig.answer("list", changed).event({ kind: "signed-in-again" }).run();
  expect(rig.calls("list")).toHaveLength(before + 2);
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
});

test("S3 rights R6: changed own rights need one list and no second sign-in", () => {
  const rig = running();
  const next = { ...own, context_id: other };
  const before = rig.calls("list").length;
  rig.event({ kind: "rights", under: next }).event({ kind: "up", under: next }).run();
  expect(signIns(rig)).toBe(0);
  expect(rig.calls("list")).toHaveLength(before + 1);
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: [] } });
});

test("S3 rights R7: a late second answer with the same list asks for no second sign-in", () => {
  const rig = hear(running(), 2n);
  const first = rig.last("list");
  rig.advance(5_000);
  const second = rig.last("list");
  expect(second.call).toBeGreaterThan(first.call);
  const say = ({ call }: typeof first) =>
    rig.event({ kind: "answer", call, answer: { request_id: "late", result: changed } }).run();
  say(first);
  rig.advance(15_000);
  expect(signIns(rig)).toBe(1);
  rig.event({ kind: "signed-in-again" }).run();
  const stated = rig.calls("list").length;
  say(second);
  rig.advance(100_000);
  expect(signIns(rig)).toBe(1);
  expect(rig.calls("list").length).toBeGreaterThan(stated);
});

test("S3 rights R8: a list whose answer is lost goes out again at its own pace, not at the brake's", () => {
  const rig = competing(running()).event({ kind: "signed-in-again" }).run();
  const stated = rig.calls("list").length;
  rig.advance(5_000);
  expect(rig.calls("list")).toHaveLength(stated + 1);
});

test("S3 rights R9: a connection that comes back is no sign-in", () => {
  const rig = competing(running());
  const before = rig.calls("list").length;
  rig.event({ kind: "down" }).event({ kind: "up", under: own }).run();
  expect(rig.calls("list")).toHaveLength(before);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.calls("list")).toHaveLength(before + 1);
});

test("S3 rights R10: a sign-in that was asked for before the newest list is not counted for it", () => {
  const rig = hear(running(), 2n);
  const first = rig.last("list");
  rig.advance(5_000);
  const answer = { request_id: "first", result: changed };
  rig.event({ kind: "answer", call: first.call, answer } as const).advance(15_000);
  expect(signIns(rig)).toBe(1);
  rig.answer("list", { ...changed, list: { ...list, list_seq: 4n } });
  const before = rig.calls("list").length;
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.calls("list")).toHaveLength(before);
  expect(signIns(rig)).toBe(2);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.calls("list")).toHaveLength(before + 1);
});

test("S3 rights R13: new rights alone are no sign-in for a list that came from elsewhere", () => {
  const rig = competing(running());
  const next = { ...own, context_id: "d".repeat(64) };
  const before = rig.calls("list").length;
  rig.event({ kind: "rights", under: next }).event({ kind: "up", under: next }).run();
  expect(rig.calls("list")).toHaveLength(before);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.calls("list")).toHaveLength(before + 1);
  expect(signIns(rig)).toBe(1);
});

test("S3 rights R11: the list of a recovery is compared before the next list on it", () => {
  const rig = new Rig().event({ kind: "up", under: own }).run().answer("list", stored(9n));
  saveAll(rig);
  hear(rig, 3n).answer("list", { ...changed, list: { ...list, list_seq: 3n } });
  const before = rig.calls("list").length;
  rig.event({ kind: "whole", words: [] }).run();
  saveAll(rig);
  expect(signIns(rig)).toBe(1);
  expect(rig.calls("list")).toHaveLength(before);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 3n }, add: [], remove: [] },
  });
});

test("S3 rights R12: mail that waits for the sign-in of an own start is told as standing still", () => {
  const rig = new Rig().event({ kind: "up", under: own }).run().answer("list", changed);
  const silent = () =>
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent");
  rig.advance(119_999);
  expect(silent()).toEqual([]);
  rig.advance(120_000);
  expect(silent()).toEqual([{ kind: "tell", notice: { kind: "mail-silent", since: 0 } }]);
});

test("S3 rights R14: a start whose whole list meets a list under other rights signs in first and stays a start", () => {
  const savedList = { at: { logId: "l1", listSeq: 1n }, topics: ["T"] };
  const rig = withOptions({ changes: [], isNew: false, savedList });
  rig.event({ kind: "up", under: own }).run().answer("list", { status: "no_list" });
  saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { start: true, whole: true } });
  rig.answer("list", changed);
  saveAll(rig);
  expect(signIns(rig)).toBe(1);
  expect(rig.calls("list")).toHaveLength(2);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, whole: false, base: { log_id: "l1", list_seq: 2n }, add: [] },
  });
  expect(rig.calls("mail")).toEqual([]);
  rig.answer("list", stored(3n));
  expect(rig.calls("mail")).toHaveLength(1);
});

test("S3 rights R15: a running program whose whole list meets a list under other rights signs in on it with start", () => {
  const rig = hear(running(), 9n).answer("list", { status: "no_list" });
  saveAll(rig);
  rig.answer("list", { ...changed, list: { ...list, list_seq: 9n } });
  saveAll(rig);
  const before = rig.calls("list").length;
  expect(signIns(rig)).toBe(1);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.calls("list")).toHaveLength(before + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, whole: false, base: { list_seq: 9n }, add: [] },
  });
});

test("S3 rights R16: a sign-in during a whole-list recovery keeps its base and its list", () => {
  const rig = hear(running(), 2n);
  const first = rig.last("list");
  rig.advance(5_000);
  const answer = { request_id: "first", result: changed };
  rig.event({ kind: "answer", call: first.call, answer } as const).run();
  rig.answer("list", { status: "no_list" });
  saveAll(rig);
  const before = rig.calls("list").length;
  expect(signIns(rig)).toBe(1);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.calls("list")).toHaveLength(before + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, whole: true, base: { log_id: "l1", list_seq: 1n }, add: [] },
  });
  expect(rig.acts.filter(({ kind }) => kind === "whole")).toEqual([]);
});
