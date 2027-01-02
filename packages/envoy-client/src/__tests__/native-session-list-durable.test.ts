import { expect, test } from "bun:test";
import {
  ack,
  copy,
  gap,
  known,
  list,
  messages,
  page,
  STORED,
  serve,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { heartbeatFence } from "../native/session";
import { listOnceSaved } from "../native/session-news";

const follow = { id: "t", topic: "T", kind: "follow" } as const;

test("FO4: a rolled-back smaller saved list adopts all the service's standing topics", () => {
  const host = new SessionRecord({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] },
  });
  const rig = host.start().answer("list", {
    status: "changed",
    context_id: "c",
    list: { ...list, list_seq: 20n, topics: ["T", "U"] },
  });
  host.saveAll(rig);
  expect(host.options.savedList?.topics).toEqual(["T", "U"]);
  expect(host.told()).toEqual({ on: ["U"], off: [] });
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [], remove: [] } });
});

test("FO5: the completed whole-list save keeps its mark until the restarted page's gap is saved, and then a word of its own ends it", () => {
  const host = new SessionRecord({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] },
  });
  let rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.saveAll(rig);
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 11n, topics: ["T"] } });
  host.saveAll(rig);
  expect(host.options.savedList?.at.listSeq).toBe(11n);
  expect(host.options.listWasAsked).toBe(true);
  rig = host.start().answer("list", { ...STORED, list: { ...list, list_seq: 12n, topics: ["T"] } });
  host.saveAll(rig);
  rig.answer("mail", page([], 0n, { gaps: [gap()] }));
  expect(rig.given()[0]?.item).toMatchObject({ kind: "gap", followsSlept: true });
  expect(host.options.savedList?.topics).toEqual(["T"]);
  host.saveGap(rig);
  expect(host.options.listWasAsked).toBe(true);
  expect(host.save(rig).listAskIsOver).toBe(true);
  expect(host.options.listWasAsked).toBe(false);
  ack(rig);
  ack(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(), list_seq: 12n, gaps: true },
    })
    .run();
  rig.answer("mail", page([], 0n, { gaps: [gap(20)] }));
  expect(rig.given().at(-1)?.item).toEqual({ kind: "gap", gap: gap(20) });
});

test("FO6: without a comparison baseline a failing list save does not hold the pending host wish", () => {
  const host = new SessionRecord({ changes: [], isNew: false });
  let rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.whole(rig, [follow]);
  rig.answer("list", { status: "changed", context_id: "c", list: { ...list, list_seq: 20n } });
  const id = rig.state.saving?.id;
  if (id === undefined) throw new Error("no save");
  const signIn = rig.last("list");
  rig.event({ kind: "save-failed", id }).run();
  expect(signIn.request).toMatchObject({ request: { start: true, add: [] } });
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 21n } });
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
  rig = host.start().answer("list", { ...STORED, list: { ...list, list_seq: 22n } });
  host.saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
});

test("FO14: the final follow settles every overtaken word before a completed-save restart", () => {
  const host = new SessionRecord({ changes: [], isNew: false });
  let rig = host.start().answer("list", STORED).answer("mail", page());
  host.saveAll(rig);
  host.change(rig, [{ id: "a", topic: "X", kind: "follow" }]);
  host.change(rig, [
    { id: "b", topic: "X", kind: "unfollow" },
    { id: "c", topic: "X", kind: "follow" },
  ]);
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 2n, topics: ["X"] } });
  host.saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { add: ["X"], remove: [] } });
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 3n, topics: ["X"] } });
  host.saveAll(rig);
  expect(host.options.changes).toEqual([]);
  expect(host.saved.flatMap(({ answered }) => answered)).toEqual(["a", "b", "c"]);
  rig = host.start().answer("list", { ...STORED, list: { ...list, list_seq: 4n, topics: ["X"] } });
  host.saveAll(rig);
  expect(rig.calls("list")).toHaveLength(1);
});

test("FO16: lost new-session whole answer repeats new_session until stored and not after a later loss", () => {
  const host = new SessionRecord({ changes: [], isNew: true });
  const rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.whole(rig, [follow]);
  const whole = rig.last("list");
  expect(rig.advance(10_000).last("list").call).toBeGreaterThan(whole.call);
  expect(rig.last("list").request).toEqual(whole.request);
  expect(rig.last("list").request).toMatchObject({
    request: { new_session: true, start: true, whole: true },
  });
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 2n, topics: ["T"] } });
  host.saveAll(rig);
  rig.answer("mail", page());
  ack(rig);
  rig
    .advance(3_600_000)
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(), list_seq: null },
    })
    .run();
  expect(rig.last("list").request).toMatchObject({ request: { new_session: false, whole: false } });
  rig.answer("list", { status: "no_list", last_write: null });
  host.saveAll(rig);
  expect(rig.last("list").request).toMatchObject({
    request: { new_session: false, start: true, whole: true },
  });
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 3n, topics: ["T"] } });
  host.saveAll(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(), list_seq: 3n, gaps: true },
    })
    .run();
  rig.answer("mail", page([], 0n, { gaps: [gap()] }));
  expect(rig.given().at(-1)?.item).toMatchObject({ kind: "gap", followsSlept: true });
});

test("FO21: a completed adopted list retains both difference notices across restart without repeating them", () => {
  const host = new SessionRecord({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] },
  });
  let rig = host.start().answer("list", {
    status: "changed",
    context_id: "c",
    list: { ...list, list_seq: 20n, topics: ["U"] },
  });
  const news = host.save(rig);
  expect(news).toMatchObject({
    list: { topics: ["U"] },
    takenOff: [{ topic: "T", reason: "changed_elsewhere" }],
    takenOn: [{ topic: "U", reason: "changed_elsewhere" }],
  });
  rig = host.start().answer("list", { ...STORED, list: { ...list, list_seq: 21n, topics: ["U"] } });
  host.saveAll(rig);
  expect(host.told()).toEqual({ on: ["U"], off: ["T"] });
  expect(rig.last("list").request).toMatchObject({ request: { saved: [] } });
});

test("FO12.1: after the heartbeat removes T1, the later follow stores only T2 and T3", () => {
  const initial = { ...list, topics: ["T1", "T2"] };
  const host = new SessionRecord({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: initial.topics },
  });
  const rig = host
    .start()
    .answer("list", { ...STORED, list: initial })
    .answer("mail", page());
  host.saveAll(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(), taken_off: new Map([["closed", ["T1"]]]) },
    })
    .run();
  host.saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { saved: ["T1"], add: [] } });
  const removed = serve(rig, {
    ...initial,
    topics: ["T2"],
    taken_off: new Map([["closed", ["T1"]]]),
  });
  host.saveAll(rig);
  host.change(rig, [{ id: "t3", topic: "T3", kind: "follow" }]);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, saved: [], add: ["T3"], remove: [] },
  });
  const standing = serve(rig, removed);
  host.saveAll(rig);
  expect(standing.topics).toEqual(["T2", "T3"]);
  expect(listOnceSaved(rig.state.follows)?.topics).toEqual(["T2", "T3"]);
  expect(host.options.savedList?.topics).toEqual(["T2", "T3"]);
  expect(host.options.changes).toEqual([]);
  expect(host.saved.flatMap(({ takenOff }) => takenOff)).toEqual([
    { topic: "T1", reason: "closed" },
  ]);
});

for (const followsAgain of [false, true]) {
  test(`FO14.${followsAgain ? "2" : "1"}: the newer ${followsAgain ? "follow" : "end"} reaches stored and X is ${followsAgain ? "present" : "absent"}`, () => {
    const host = new SessionRecord({ changes: [], isNew: false });
    const rig = host.start().answer("list", STORED).answer("mail", page());
    host.saveAll(rig);
    host.change(rig, [{ id: "follow-x", topic: "X", kind: "follow" }]);
    rig.advance(1000);
    host.change(rig, [{ id: "end-x", topic: "X", kind: "unfollow" }]);
    if (followsAgain) host.change(rig, [{ id: "again-x", topic: "X", kind: "follow" }]);
    rig.advance(4000);
    const first = serve(rig, list);
    host.saveAll(rig);
    expect(rig.last("list").request).toMatchObject({
      request: { start: false, add: followsAgain ? ["X"] : [], remove: followsAgain ? [] : ["X"] },
    });
    const topics = followsAgain ? ["X"] : [];
    const standing = serve(rig, first);
    host.saveAll(rig);
    expect(standing.topics).toEqual(topics);
    expect(listOnceSaved(rig.state.follows)?.topics).toEqual(topics);
    expect(host.options.savedList?.topics).toEqual(topics);
    expect(host.options.changes).toEqual([]);
    expect(host.saved.flatMap(({ answered }) => answered)).toEqual(
      followsAgain ? ["follow-x", "end-x", "again-x"] : ["follow-x", "end-x"]
    );
    const count = rig.calls("list").length;
    rig.advance(120_000);
    expect(rig.calls("list")).toHaveLength(count);
  });
}

test("FO19.1: partial whole acceptance keeps the accepted order and opens mail after list_full", () => {
  const host = new SessionRecord({ changes: [], isNew: false });
  const rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.whole(rig, [
    { id: "t3", topic: "T3", kind: "follow" },
    { id: "t1", topic: "T1", kind: "follow" },
    { id: "t2", topic: "T2", kind: "follow" },
    { id: "t4", topic: "T4", kind: "follow" },
  ]);
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, whole: true, add: ["T3", "T1", "T2", "T4"] },
  });
  const whole = rig.last("list").request;
  if (whole.verb !== "list" || "end" in whole.request) throw new Error("no whole list");
  const accepted = whole.request.add.slice(0, 2);
  rig.answer("list", {
    ...STORED,
    list: { ...list, list_seq: 2n, topics: accepted },
    refused: whole.request.add.slice(2).map((topic) => ({ topic, reason: "list_full" })),
  });
  host.saveAll(rig);
  expect(host.saved.flatMap(({ refused }) => refused)).toEqual([
    { topic: "T2", reason: "list_full" },
    { topic: "T4", reason: "list_full" },
  ]);
  expect(listOnceSaved(rig.state.follows)?.topics).toEqual(["T3", "T1"]);
  expect(host.options.savedList?.topics).toEqual(["T3", "T1"]);
  expect(host.options.changes).toEqual([]);
  expect(rig.calls("mail")).toHaveLength(1);
  rig.answer("mail", page([copy(1)]));
  expect(messages(rig)).toEqual(["m1"]);
  host.handle(rig, "m1");
  ack(rig);
  const count = rig.calls("list").length;
  rig.advance(120_000);
  expect(rig.calls("list")).toHaveLength(count);
});

test("FO17: a topic in later is not told as gone while a save is slow, and the library's own follow of it goes out after its time", () => {
  const savedList = { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["C", "B"] };
  const host = new SessionRecord({ changes: [], isNew: false, listWasAsked: true, savedList });
  const rig = host.start();
  const stored = (list_seq: bigint, topics: readonly string[]) => ({
    ...STORED,
    list: { ...list, list_seq, topics },
  });
  rig.answer("list", stored(11n, ["C", "B"]));
  host.change(rig, [{ id: "x", topic: "X", kind: "follow" }]);
  rig.answer("list", { status: "no_list", last_write: null });
  expect(rig.last("list").request).toMatchObject({ request: { whole: true, add: ["C", "B"] } });
  const later = { topics: ["C"], retry_after_ms: 30_000 };
  rig.answer("list", { ...stored(12n, ["B"]), later });
  expect(rig.last("list").request).toMatchObject({ request: { whole: false, add: ["X"] } });
  rig.answer("list", stored(13n, ["B", "X"]));
  expect(host.saved).toEqual([]);
  host.saveAll(rig);
  expect(host.told()).toEqual({ on: [], off: [] });
  expect(host.options.changes).toMatchObject([{ topic: "C", kind: "follow" }]);
  const lists = rig.calls("list").length;
  rig.advance(29_999);
  expect(rig.calls("list")).toHaveLength(lists);
  rig.advance(30_000);
  expect(rig.last("list").request).toMatchObject({ request: { add: ["C"], remove: [] } });
  rig.answer("list", stored(14n, ["B", "X", "C"]));
  host.saveAll(rig);
  expect(host.told()).toEqual({ on: [], off: [] });
  expect(host.options).toMatchObject({ changes: [], savedList: { topics: ["B", "X", "C"] } });
});
