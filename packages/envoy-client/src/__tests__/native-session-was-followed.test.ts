import { expect, test } from "bun:test";
import type { TopicChange } from "../../src/native/session-news";
import type { SessionEvent } from "../../src/native/session-state";
import { ack, gap, known, list, page, STORED } from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { heartbeatFence } from "../native/session";

const marked = { id: "t", topic: "T", kind: "follow", wasFollowed: true } as const;
const { wasFollowed: _, ...first } = marked;
const winner = { ...list, log_id: "l2", list_seq: 3n, topics: ["U"] };
const changed = { status: "changed", context_id: "c", list: winner } as const;
const restored = { topic: "T", reason: "changed_elsewhere" } as const;

function race(...words: readonly TopicChange[]) {
  const host = new SessionRecord({ changes: [], isNew: false });
  const rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.whole(rig, words);
  rig.answer("list", changed);
  return { host, rig };
}

function finish(host: SessionRecord, rig: ReturnType<SessionRecord["start"]>): void {
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
  rig.answer("list", { ...STORED, list: { ...winner, list_seq: 4n } }).answer("mail", page());
  host.saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
  rig.answer("list", { ...STORED, list: { ...winner, list_seq: 5n, topics: ["U", "T"] } });
  host.saveAll(rig);
  expect(host.options.changes).toEqual([]);
}

test("FO6: the host's mark tells a restored topic without a saved list, and the sign-in waits for that save", () => {
  const { host, rig } = race(marked);
  const lists = rig.calls("list").length;
  const id = rig.state.saving?.id;
  if (id === undefined) throw new Error("no save is open");
  rig.event({ kind: "save-failed", id }).run();
  expect(rig.calls("list")).toHaveLength(lists);
  expect(host.save(rig)).toMatchObject({ takenOn: [restored], takenOff: [] });
  finish(host, rig);
  expect(host.told()).toEqual({ on: ["T"], off: [] });
});

test("FO6: without mark and saved list nothing is told, and the sign-in goes out while the save is open", () => {
  const { host, rig } = race(first);
  expect(rig.state.saving).toBeDefined();
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
  host.saveAll(rig);
  finish(host, rig);
  expect(host.told()).toEqual({ on: [], off: [] });
});

test("FO6: a second follow before that save shares its loss, so the topic is told once", () => {
  const { host, rig } = race(marked);
  host.change(rig, [{ ...marked, id: "t2" }]);
  host.saveAll(rig);
  expect(host.options.changes).toEqual([first, { ...first, id: "t2" }]);
  expect([...rig.state.follows.changes.values()]).toEqual([
    { ...first, id: "t2", before: [{ id: "t", kind: "follow" }] },
  ]);
  const again = host.start().answer("list", { status: "no_list", last_write: null });
  host.saveAll(again);
  again.answer("list", { ...changed, list: { ...winner, list_seq: 9n } });
  host.saveAll(again);
  expect(host.told().on).toEqual(["T"]);
});

test("FO6: an end and a new follow while that save is open leave one notice and the newest wish", () => {
  const { host, rig } = race(marked);
  host.change(rig, [{ id: "end", topic: "T", kind: "unfollow" }]);
  host.change(rig, [{ ...first, id: "t2" }]);
  host.saveAll(rig);
  finish(host, rig);
  expect(host.told()).toEqual({ on: ["T"], off: [] });
});

for (const cut of ["before", "after"] as const) {
  test(`FO6: a crash ${cut} that save keeps the mark or its notice`, () => {
    const { host, rig } = race(marked);
    if (cut === "after") host.save(rig);
    expect(host.options.changes).toEqual([cut === "after" ? first : marked]);
    const again = host.start();
    if (cut === "before") {
      again.answer("list", { status: "no_list", last_write: null });
      host.saveAll(again);
      host.whole(again, [marked]);
      again.answer("list", changed);
      host.saveAll(again);
    }
    finish(host, again);
    expect(host.told()).toEqual({ on: ["T"], off: [] });
  });
}

test("FO6: a stop before that save repeats the recovery, though the program that starts asks with a null base", () => {
  const { host } = race(marked);
  expect(host.options.listWasAsked).toBe(true);
  const rig = host.start();
  expect(rig.last("list").request).toMatchObject({ request: { base: null, whole: false } });
  rig.answer("list", changed);
  const lists = rig.calls("list").length;
  host.whole(rig, [marked]);
  expect(rig.calls("list")).toHaveLength(lists);
  expect(host.save(rig)).toMatchObject({ takenOn: [restored], takenOff: [] });
  expect(rig.calls("list")).toHaveLength(lists + 1);
  finish(host, rig);
  expect(host.told()).toEqual({ on: ["T"], off: [] });
});

test("FO6: the same answer to a repeated whole list tells the restored topic no second time", () => {
  const host = new SessionRecord({ changes: [], isNew: false });
  const rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.whole(rig, [marked]);
  const older = rig.last("list").call;
  rig.advance(10_000);
  const newer = rig.last("list").call;
  expect(newer).toBeGreaterThan(older);
  for (const call of [older, newer]) {
    const answer = { request_id: `${call}`, result: changed };
    rig.event({ kind: "answer", call, answer } as SessionEvent).run();
  }
  host.saveAll(rig);
  finish(host, rig);
  expect(host.told()).toEqual({ on: ["T"], off: [] });
});

test("FO6: once that save has ended, a list of another program holds no sign-in back", () => {
  const { host, rig } = race(marked);
  host.saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
  rig.answer("list", { ...changed, list: { ...winner, list_seq: 6n, topics: ["U", "V"] } });
  rig.advance(rig.now + 5_000);
  expect(rig.state.saving).toBeDefined();
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, base: { log_id: "l2", list_seq: 6n } },
  });
});

test("FO17: the mark tells nothing on a later stored list while its topic still waits", () => {
  const host = new SessionRecord({ changes: [], isNew: false });
  const rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.whole(rig, [marked]);
  rig.answer("list", {
    ...STORED,
    list: { ...list, list_seq: 11n, topics: [] },
    later: { topics: ["T"], retry_after_ms: 30_000 },
  });
  host.saveAll(rig);
  host.change(rig, [{ id: "v", topic: "V", kind: "follow" }]);
  const calls = rig.calls("list").length;
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 12n, topics: ["V"] } });
  expect(rig.state.follows.news.some(({ holds }) => holds === "list")).toBe(false);
  host.saveAll(rig);
  expect(host.options.changes).toEqual([marked]);
  rig.advance(30_000);
  expect(rig.calls("list")).toHaveLength(calls + 1);
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
  expect(host.told()).toEqual({ on: [], off: [] });
});

test("FO26: a start without a saved list takes the service's list in and tells no difference", () => {
  const host = new SessionRecord({ changes: [], isNew: false });
  const taken_off = new Map([["no_right", ["P"]]]);
  const rig = host.start().answer("list", { ...changed, list: { ...winner, taken_off } });
  host.saveAll(rig);
  expect(host.options.savedList?.topics).toEqual(["U"]);
  expect(host.saved.flatMap(({ takenOn }) => takenOn)).toEqual([]);
  expect(host.saved.flatMap(({ takenOff }) => takenOff)).toEqual([
    { topic: "P", reason: "no_right" },
  ]);
});

test("FO6 v33: a failed notice save retains every waiting follow's mark until success", () => {
  const { host, rig } = race(marked);
  host.change(rig, [{ ...marked, id: "t2" }]);
  const id = rig.state.saving?.id;
  if (id === undefined) throw new Error("no notice save");
  const count = rig.calls("list").length;
  rig.event({ kind: "save-failed", id }).run().advance(4999);
  expect(host.options.changes).toEqual([marked, { ...marked, id: "t2" }]);
  expect([...rig.state.follows.changes.values()][0]?.wasFollowed).toBe(true);
  expect([...rig.state.follows.changes.values()][0]?.before).toEqual([
    { id: "t", kind: "follow", wasFollowed: true },
  ]);
  expect(rig.calls("list")).toHaveLength(count);
  rig.advance(5000);
  host.saveAll(rig);
  expect(host.options.changes).toEqual([first, { ...first, id: "t2" }]);
  expect([...rig.state.follows.changes.values()][0]?.wasFollowed).toBeUndefined();
  expect([...rig.state.follows.changes.values()][0]?.before).toEqual([{ id: "t", kind: "follow" }]);
  finish(host, rig);
  expect(host.told()).toEqual({ on: ["T"], off: [] });
});

test("FO6 v33: an end during the notice save remains the newest wish through its stored answer", () => {
  const { host, rig } = race(marked);
  host.change(rig, [{ id: "end-t", topic: "T", kind: "unfollow" }]);
  host.saveAll(rig);
  rig.answer("list", { ...STORED, list: { ...winner, list_seq: 4n } });
  host.saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { add: [], remove: ["T"] } });
  rig.answer("list", { ...STORED, list: { ...winner, list_seq: 5n } });
  host.saveAll(rig);
  expect(host.options.changes).toEqual([]);
  expect(host.options.savedList?.topics).toEqual(["U"]);
  expect(host.told()).toEqual({ on: ["T"], off: [] });
});

for (const at of ["before-sign-in", "before-add-back"] as const) {
  test(`FO6 v33: a repeated follow ${at} after notice save inherits its cleared mark`, () => {
    const { host, rig } = race(marked);
    host.saveAll(rig);
    if (at === "before-add-back") {
      rig.answer("list", { ...STORED, list: { ...winner, list_seq: 4n } });
      host.saveAll(rig);
    }
    const latest = host.options.changes.at(-1);
    if (latest === undefined) throw new Error("missing pending follow");
    host.change(rig, [{ ...latest, id: "again-t" }]);
    expect(host.options.changes.every((word) => word.wasFollowed === undefined)).toBe(true);
    expect([...rig.state.follows.changes.values()][0]?.wasFollowed).toBeUndefined();
    if (at === "before-sign-in") {
      rig.answer("list", { ...STORED, list: { ...winner, list_seq: 4n } });
      host.saveAll(rig);
    }
    rig.answer("list", { ...STORED, list: { ...winner, list_seq: 5n, topics: ["U", "T"] } });
    host.saveAll(rig);
    if (at === "before-add-back") {
      rig.answer("list", { ...STORED, list: { ...winner, list_seq: 6n, topics: ["U", "T"] } });
      host.saveAll(rig);
    }
    expect(host.options.changes).toEqual([]);
    expect(host.told()).toEqual({ on: ["T"], off: [] });
    expect(rig.acts.filter(({ kind }) => kind === "whole")).toHaveLength(1);
  });
}

test("FO6 v33: an unmarked restart with no durably saved topic adopts the service list", () => {
  const host = new SessionRecord({ changes: [], isNew: false });
  host.start().answer("list", { status: "no_list", last_write: null });
  const again = host.start().answer("list", changed);
  host.saveAll(again);
  expect(again.acts.filter(({ kind }) => kind === "whole")).toEqual([]);
  expect(host.options.changes).toEqual([]);
  expect(host.told()).toEqual({ on: [], off: [] });
  again.answer("list", { ...STORED, list: { ...winner, list_seq: 4n } });
  host.saveAll(again);
  expect(again.calls("list")).toHaveLength(2);
  expect(host.options.savedList?.topics).toEqual(["U"]);
});

for (const isSaved of [false, true]) {
  test(`FO17 v33: a marked deferred host follow stays ordinary after restart ${isSaved ? "after" : "before"} its answer save`, () => {
    const host = new SessionRecord({ changes: [], isNew: false });
    let rig = host.start().answer("list", { status: "no_list", last_write: null });
    host.whole(rig, [marked]);
    rig.answer("list", {
      ...STORED,
      list: { ...list, list_seq: 11n },
      later: { topics: ["T"], retry_after_ms: 30_000 },
    });
    if (isSaved) host.saveAll(rig);
    rig = host.start().answer("list", { ...STORED, list: { ...list, list_seq: 12n } });
    expect(rig.state.follows.news.some(({ holds }) => holds === "list")).toBe(false);
    expect(rig.state.follows.news.flatMap(({ news }) => news.takenOn)).toEqual([]);
    host.saveAll(rig);
    expect(host.options.changes).toEqual([marked]);
    expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
    rig.answer("list", { ...STORED, list: { ...list, list_seq: 13n, topics: ["T"] } });
    host.saveAll(rig);
    expect(host.options.changes).toEqual([]);
    expect(host.told()).toEqual({ on: [], off: [] });
  });
}

test("FO6 v34: a new session's competing whole list creates no restoration notice or save gate", () => {
  const host = new SessionRecord({ changes: [], isNew: true });
  const rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.whole(rig, [first]);
  rig.answer("list", changed);
  expect(rig.state.saving).toBeDefined();
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, new_session: true, whole: false, add: [] },
  });
  host.saveAll(rig);
  finish(host, rig);
  expect(host.told()).toEqual({ on: [], off: [] });
});

for (const between of ["another change", "restart before save", "restart after save"]) {
  test(`FO17 v34: marked deferred T retains both page gaps across ${between}`, () => {
    const host = new SessionRecord({ changes: [], isNew: false });
    let rig = host.start().answer("list", { status: "no_list", last_write: null });
    host.whole(rig, [marked]);
    const later = { topics: ["T"], retry_after_ms: 30_000 };
    rig.answer("list", { ...STORED, list: { ...list, list_seq: 11n }, later });
    if (between !== "restart before save") host.saveAll(rig);
    const other = between === "another change" ? ["V"] : [];
    if (between === "another change") host.change(rig, [{ id: "v", topic: "V", kind: "follow" }]);
    else rig = host.start();
    rig.answer("list", { ...STORED, list: { ...list, list_seq: 12n, topics: other } });
    host.saveAll(rig);
    rig.answer("mail", page([], 0n, { gaps: [gap()] }));
    expect(rig.given().at(-1)?.item).toMatchObject({ kind: "gap", followsSlept: true });
    host.saveGap(rig);
    expect(host.options.listWasAsked).toBe(true);
    host.saveAll(rig);
    expect(host.options.listWasAsked).toBe(false);
    ack(rig);
    ack(rig);
    rig.advance(30_000);
    expect(host.options.changes).toEqual([marked]);
    expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
    rig.answer("list", { ...STORED, list: { ...list, list_seq: 13n, topics: [...other, "T"] } });
    host.saveAll(rig);
    const mail = { ...known(), list_seq: 13n, gaps: true };
    rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
    rig.answer("mail", page([], 0n, { gaps: [gap(20)] }));
    expect(rig.given().at(-1)?.item).toEqual({ kind: "gap", gap: gap(20) });
    expect(host.options.changes).toEqual([]);
    expect(host.told()).toEqual({ on: [], off: [] });
  });
}
