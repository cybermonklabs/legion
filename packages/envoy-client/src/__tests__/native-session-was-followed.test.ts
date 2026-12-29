import { expect, test } from "bun:test";
import type { TopicChange } from "../../src/native/session-news";
import { list, page, STORED } from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";

const marked = { id: "t", topic: "T", kind: "follow", wasFollowed: true } as const;
const { wasFollowed: _, ...first } = marked;
const winner = { ...list, log_id: "l2", list_seq: 3n, topics: ["U"] };
const changed = { status: "changed", context_id: "c", list: winner } as const;
const restored = { topic: "T", reason: "changed_elsewhere" } as const;

/** The host has no saved list, the service none either, and another program's whole list came first. */
function race(...words: readonly TopicChange[]) {
  const host = new SessionRecord({ changes: [], isNew: false });
  const rig = host.start().answer("list", { status: "no_list" });
  host.whole(rig, words);
  rig.answer("list", changed);
  return { host, rig };
}

/** The sign-in on the winner's list, and then the changes that still wait. */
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
  const again = host.start().answer("list", { status: "no_list" });
  host.saveAll(again);
  host.whole(again, [first, { ...first, id: "t2" }]);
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
      again.answer("list", { status: "no_list" });
      host.saveAll(again);
      host.whole(again, [marked]);
      again.answer("list", changed);
      host.saveAll(again);
    }
    finish(host, again);
    expect(host.told()).toEqual({ on: ["T"], off: [] });
  });
}

test("FO17: the mark tells nothing on a later stored list while its topic still waits", () => {
  const host = new SessionRecord({ changes: [], isNew: false });
  const rig = host.start().answer("list", { status: "no_list" });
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
  expect(rig.state.follows.recovery).toBeUndefined();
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
