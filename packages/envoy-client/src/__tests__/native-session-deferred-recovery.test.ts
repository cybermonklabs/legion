import { expect, test } from "bun:test";
import {
  ack,
  copy,
  gap,
  idle,
  known,
  list,
  messages,
  page,
  STORED,
  saveAll,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { heartbeatFence } from "../native/session";

const a = { id: "a", topic: "A", kind: "follow" } as const;
const b = { id: "b", topic: "B", kind: "follow" } as const;
const waits = { topics: ["A"], retry_after_ms: 30_000 };

const savedList = { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] };
const later = { topics: ["T"], retry_after_ms: 30000 };
const deferred = { ...list, list_seq: 11n, list_id: "deferred", topics: [] };

for (const cut of ["before-save", "during-prior", "during-complete"] as const) {
  test(`FO17 ${cut}: a deferred remembered whole leaves an atomic list and pending follow`, () => {
    const host = new SessionRecord({ changes: [], isNew: false, savedList });
    let rig = host.start().answer("list", { status: "no_list", last_write: null });
    host.saveAll(rig);
    rig.answer("list", { ...STORED, list: deferred, later });
    const news = rig.state.follows.news.at(-1)?.news;
    expect(news).toMatchObject({
      list: { at: { logId: "l1", listSeq: 11n, write: list.write }, topics: [] },
      changes: [{ id: "deferred/T", topic: "T", kind: "follow" }],
      takenOff: [],
    });
    if (cut === "during-prior") {
      const id = rig.state.saving?.id;
      if (id === undefined) throw new Error("no save");
      rig.event({ kind: "save-failed", id }).run();
    }
    if (cut === "during-complete") host.saveAll(rig);
    expect(host.options.savedList?.at.listSeq).toBe(cut === "during-complete" ? 11n : 10n);
    expect(host.options.changes).toEqual(
      cut === "during-complete" ? [{ id: "deferred/T", topic: "T", kind: "follow" }] : []
    );
    rig = host.start();
    if (cut === "during-complete") {
      rig.answer("list", { ...STORED, list: { ...list, list_seq: 12n } });
      host.saveAll(rig);
      expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
      rig.answer("list", { ...STORED, list: { ...list, list_seq: 13n, topics: ["T"] } });
      host.saveAll(rig);
      expect(host.options.changes).toEqual([]);
    } else {
      rig.answer("list", { status: "changed", context_id: "c", list: deferred });
      host.saveAll(rig);
      rig.answer("list", { ...STORED, list: { ...deferred, list_seq: 12n } });
      host.saveAll(rig);
      expect(rig.state.follows.changes.size).toBe(0);
      expect(host.told()).toEqual({ on: [], off: ["T"] });
      expect(rig.calls("list")).toHaveLength(2);
    }
  });
}

test("FO17: a topic that waits for ten minutes is told after two, stops no mail, and is taken in the end", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [a, b] }).run();
  const first = rig.calls("list").length;
  for (let now = 0; now < 600_000; now += 30_000) {
    rig.advance(now);
    expect(rig.calls("list")).toHaveLength(first + now / 30_000);
    expect(rig.last("list").request).toMatchObject({
      request: { start: false, add: now === 0 ? ["A", "B"] : ["A"] },
    });
    rig.answer("list", { ...STORED, list: { ...list, topics: ["B"] }, later: waits });
    saveAll(rig);
    if (now !== 120_000) continue;
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
    expect(messages(rig)).toEqual(["m1"]);
    rig.word("m1", "handled");
    ack(rig);
  }
  rig.advance(600_000).answer("list", { ...STORED, list: { ...list, topics: ["A", "B"] } });
  saveAll(rig);
  rig.advance(1_200_000);
  expect(rig.calls("list")).toHaveLength(first + 20);
  expect(rig.state.follows.changes.size).toBe(0);
  expect(rig.acts.flatMap((act) => (act.kind === "tell" ? [act.notice] : []))).toEqual([
    { kind: "changes-silent", since: 0, topics: ["A"] },
    { kind: "changes-answered", topics: ["A"] },
  ]);
});

test("FO17: the gap of a whole list's topic that had to wait reaches the host once the topic is taken", () => {
  const host = new SessionRecord({ changes: [], isNew: false });
  const rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.whole(rig, [a, b]);
  rig.answer("list", { ...STORED, list: { ...list, topics: ["B"] }, later: waits });
  rig.answer("mail", page([copy(1)]));
  host.saveAll(rig);
  expect(messages(rig)).toEqual(["m1"]);
  rig.advance(30_000);
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 2n, topics: ["A", "B"] } });
  host.saveAll(rig);
  const mail = { ...known(1n), list_seq: 2n, gaps: true };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
  rig.answer("mail", page([], 1n, { gaps: [gap()] }));
  expect(rig.given().at(-1)?.item).toMatchObject({ kind: "gap", gap: gap() });
  expect(host.options.changes).toEqual([]);
});

for (const isSaved of [false, true]) {
  test(`FO17: a crash ${isSaved ? "after" : "before"} the save of a whole list keeps the host's own topic, and makes no second change`, () => {
    const host = new SessionRecord({ changes: [], isNew: false });
    let rig = host.start().answer("list", { status: "no_list", last_write: null });
    host.whole(rig, [a, b]);
    rig.answer("list", { ...STORED, list: { ...list, topics: ["B"] }, later: waits });
    expect(rig.state.follows.news.flatMap(({ news }) => news.changes ?? [])).toEqual([]);
    if (isSaved) host.saveAll(rig);
    expect(host.options.changes).toEqual(isSaved ? [a] : [a, b]);
    rig = host.start();
    expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
    rig.answer("list", { ...STORED, list: { ...list, list_seq: 2n, topics: ["B"] } });
    host.saveAll(rig);
    expect(rig.last("list").request).toMatchObject({
      request: { start: false, add: isSaved ? ["A"] : ["A", "B"] },
    });
    rig.answer("list", { ...STORED, list: { ...list, list_seq: 3n, topics: ["A", "B"] } });
    host.saveAll(rig);
    expect(host.options.changes).toEqual([]);
  });
}

test.each([
  { when: "while its wait runs", at: 30_000, own: [] },
  { when: "once its wait is over and its follow has gone out", at: 76_000, own: ["T"] },
])(
  "FO34 and FO17: a list that is lost again $when names the topic from later in the next whole list too",
  ({ at, own }) => {
    const host = new SessionRecord({ changes: [], isNew: false, savedList });
    const rig = host.start().answer("list", { status: "no_list", last_write: null });
    host.saveAll(rig);
    const minute = { topics: ["T"], retry_after_ms: 60_000 };
    rig.answer("list", { ...STORED, list: deferred, later: minute });
    host.saveAll(rig);
    rig.answer("mail", page()).advance(at);
    if (own.length === 0) host.change(rig, [b]);
    const { request } = rig.last("list");
    expect(request).toMatchObject({
      request: { whole: false, add: own.length === 0 ? ["B"] : own },
    });
    rig.answer("list", { status: "no_list", last_write: null });
    host.saveAll(rig);
    const { request: next } = rig.last("list");
    if (next.verb !== "list" || "end" in next.request) throw new Error("no whole list");
    expect(next.request.whole).toBe(true);
    expect(next.request.add).toContain("T");
  }
);

test("FO17: an end made during the save of the library's own follow wins after a crash too", () => {
  const host = new SessionRecord({ changes: [], isNew: false, savedList });
  let rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.saveAll(rig);
  rig.answer("list", { ...STORED, list: deferred, later });
  const end = { id: "end-t", topic: "T", kind: "unfollow" } as const;
  host.change(rig, [end]);
  host.saveAll(rig);
  expect(host.options.changes).toEqual([{ id: "deferred/T", topic: "T", kind: "follow" }, end]);
  rig = host.start().answer("list", { ...STORED, list: { ...deferred, list_seq: 12n } });
  host.saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { add: [], remove: ["T"] } });
  rig.answer("list", { ...STORED, list: { ...deferred, list_seq: 13n } });
  host.saveAll(rig);
  expect(host.options.changes).toEqual([]);
  expect(rig.calls("list")).toHaveLength(2);
});

for (const isSaved of [false, true]) {
  test(`FO17: a base far too high whose list came back lower, with a crash ${isSaved ? "after" : "before"} its save`, () => {
    const high = { at: { logId: "l1", listSeq: 5_000_000n, write: list.write }, topics: ["T"] };
    const low = { ...deferred, list_seq: 90_180n };
    const host = new SessionRecord({ changes: [], isNew: false, savedList: high });
    let rig = host.start().answer("list", { status: "no_list", last_write: null });
    host.saveAll(rig);
    rig.answer("list", { ...STORED, list: low, later });
    if (isSaved) host.saveAll(rig);
    rig = host.start();
    const base = { log_id: "l1", list_seq: isSaved ? 90_180n : 5_000_000n };
    expect(rig.last("list").request).toMatchObject({ request: { start: true, base, add: [] } });
    if (!isSaved) {
      rig.answer("list", { status: "changed", context_id: "c", list: low });
      host.whole(rig, [{ id: "t", topic: "T", kind: "follow" }]);
      expect(rig.calls("list")).toHaveLength(1);
      host.saveAll(rig);
    }
    rig.answer("list", { ...STORED, list: { ...low, list_seq: 90_181n } });
    host.saveAll(rig);
    expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
    expect(host.told()).toEqual({ on: isSaved ? [] : ["T"], off: [] });
  });
}
