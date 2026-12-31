import { expect, test } from "bun:test";
import type { SessionList } from "@legion/contracts/envoy-native";
import {
  copy,
  known,
  list,
  messages,
  page,
  reconnect,
  STORED,
  serve,
  textOf,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { heartbeatFence } from "../native/session";

const base = { at: { logId: "l1", listSeq: 90211n, write: list.write }, topics: ["T", "U"] };
const lower = { ...list, list_seq: 90180n, topics: ["U"] };
const words = [
  { id: "t", topic: "T", kind: "follow" },
  { id: "u", topic: "U", kind: "follow" },
] as const;

for (const newest of [90180n, 90300n]) {
  for (const answer of ["changed", "no_list"] as const) {
    test(`LO11 ${newest} ${answer}: repeated heartbeat differences start one base-bound query`, () => {
      const host = new SessionRecord({ changes: [], isNew: false, savedList: base });
      const rig = host
        .start()
        .answer("list", { ...STORED, list: { ...list, list_seq: 90211n, topics: ["T", "U"] } })
        .answer("mail", page());
      host.saveAll(rig);
      const fence = heartbeatFence(rig.state, rig.now);
      for (let n = 0; n < 3; n++)
        rig.event({ kind: "heartbeat", fence, mail: { ...known(), list_seq: newest } }).run();
      expect(rig.calls("list")).toHaveLength(2);
      expect(rig.last("list").request).toMatchObject({
        request: {
          start: false,
          whole: false,
          base: { log_id: "l1", list_seq: 90211n },
          add: [],
          remove: [],
        },
      });
      expect(rig.state.follows.firstList?.list_seq).toBe(90211n);
      if (answer === "changed") {
        rig.answer("list", {
          status: "changed",
          context_id: "c",
          list: { ...list, list_seq: 90301n, topics: ["U"] },
        });
        host.saveAll(rig);
        expect(host.told()).toEqual({ on: [], off: ["T"] });
        expect(rig.calls("list")).toHaveLength(2);
      } else {
        rig.answer("list", { status: "no_list", last_write: null });
        host.saveAll(rig);
        expect(rig.last("list").request).toMatchObject({
          request: {
            start: true,
            whole: true,
            base: { log_id: "l1", list_seq: 90211n },
            add: ["T", "U"],
          },
        });
        const count = rig.calls("list").length;
        for (let n = 0; n < 3; n++)
          rig
            .event({
              kind: "heartbeat",
              fence: heartbeatFence(rig.state, rig.now),
              mail: { ...known(), list_seq: null },
            })
            .run();
        expect(rig.calls("list")).toHaveLength(count);
        rig.answer("list", { ...STORED, list: { ...list, list_seq: 90301n, topics: ["T", "U"] } });
        host.saveAll(rig);
      }
      expect(rig.state.follows.base?.list_seq).toBe(90301n);
    });
  }
}

for (const number of [90211n, 5000000n]) {
  test(`LO11 lower ordinary base ${number}: changes follow their saved recovery without a sign-in`, () => {
    const savedList = { ...base, at: { ...base.at, listSeq: number } };
    const host = new SessionRecord({ changes: [], isNew: false, savedList });
    const rig = host
      .start()
      .answer("list", { ...STORED, list: { ...list, list_seq: number, topics: ["T", "U"] } })
      .answer("mail", page());
    host.saveAll(rig);
    host.change(rig, [{ id: "end-u", topic: "U", kind: "unfollow" }]);
    expect(rig.last("list").request).toMatchObject({ request: { start: false } });
    rig.answer("list", { status: "changed", context_id: "c", list: lower });
    expect(rig.acts.filter(({ kind }) => kind === "whole")).toHaveLength(1);
    host.whole(rig, words);
    const calls = rig.calls("list").length;
    const id = rig.state.saving?.id;
    if (id === undefined) throw new Error("no recovery save");
    rig.event({ kind: "save-failed", id }).run().advance(4999);
    expect(rig.calls("list")).toHaveLength(calls);
    host.saveAll(rig);
    expect(rig.last("list").request).toMatchObject({
      request: {
        start: false,
        whole: false,
        base: { log_id: "l1", list_seq: 90180n },
        add: ["T"],
        remove: ["U"],
      },
    });
    expect(host.told()).toEqual({ on: ["T"], off: [] });
    rig.answer("list", { ...STORED, list: { ...lower, list_seq: 90212n, topics: ["T"] } });
    host.saveAll(rig);
    expect(host.options.changes).toEqual([]);
  });
}

for (const change of ["a new connection", "new rights"] as const)
  test(`LO11: a lower answer to a try from before ${change} asks the host for nothing and changes nothing`, () => {
    const host = new SessionRecord({ changes: [], isNew: false, savedList: base });
    const rig = host
      .start()
      .answer("list", { ...STORED, list: { ...list, list_seq: 90211n, topics: ["T", "U"] } })
      .answer("mail", page());
    host.saveAll(rig);
    host.change(rig, [{ id: "end-u", topic: "U", kind: "unfollow" }]);
    const { call } = rig.last("list");
    if (change === "a new connection") reconnect(rig);
    else rig.event({ kind: "rights" }).event({ kind: "up" }).run();
    const state = textOf(rig.state);
    const acts = rig.acts.length;
    const result = { status: "changed", context_id: "c", list: lower } as const;
    rig.event({ kind: "answer", call, answer: { request_id: "old", result } }).run();
    expect(textOf(rig.state)).toBe(state);
    expect(rig.acts).toHaveLength(acts);
  });

for (const cut of ["before-topics", "between-saves", "after-list"] as const) {
  test(`LO11 ${cut}: lower ordinary recovery keeps its durable topics notice and new base`, () => {
    const host = new SessionRecord({ changes: [], isNew: false, savedList: base });
    let rig = host
      .start()
      .answer("list", { ...STORED, list: { ...list, list_seq: 90211n, topics: ["T", "U"] } })
      .answer("mail", page());
    host.saveAll(rig);
    host.change(rig, [{ id: "end-u", topic: "U", kind: "unfollow" }]);
    rig.answer("list", { status: "changed", context_id: "c", list: lower });
    if (cut !== "before-topics") host.whole(rig, words);
    if (cut === "after-list") host.saveAll(rig);
    expect(host.options.savedList?.at.listSeq).toBe(cut === "after-list" ? 90180n : 90211n);
    if (cut === "after-list")
      expect(rig.last("list").request).toMatchObject({
        request: { start: false, add: ["T"], remove: ["U"] },
      });
    rig = host.start();
    expect(rig.last("list").request).toMatchObject({
      request: { start: true, base: { list_seq: cut === "after-list" ? 90180n : 90211n }, add: [] },
    });
    if (cut !== "after-list") {
      rig.answer("list", { status: "changed", context_id: "c", list: lower });
      host.whole(rig, words);
      host.saveAll(rig);
    }
    rig.answer("list", { ...STORED, list: { ...lower, list_seq: 90212n } });
    host.saveAll(rig);
    expect(rig.last("list").request).toMatchObject({
      request: { start: false, add: ["T"], remove: ["U"] },
    });
    rig.answer("list", { ...STORED, list: { ...lower, list_seq: 90213n, topics: ["T"] } });
    host.saveAll(rig);
    expect(host.told()).toEqual({ on: ["T"], off: [] });
    expect(host.options.changes).toEqual([]);
    expect(host.options.savedList?.at.listSeq).toBe(90213n);
  });
}

test("LO11, last run: a topic whose save is slow outlives a restart after any step of a lower answer", () => {
  const follow = { id: "3", topic: "B", kind: "follow" } as const;
  const before = { ...list, list_seq: 90210n, topics: ["T", "U"] };
  let steps = Number.POSITIVE_INFINITY;
  for (let stop = 0; stop <= steps; stop += 1) {
    let left = stop;
    const host = new SessionRecord({
      changes: [],
      isNew: false,
      savedList: { at: { logId: "l1", listSeq: 90210n, write: list.write }, topics: ["T", "U"] },
    });
    const topics = () => [
      ...(host.options.savedList?.topics ?? []).map(
        (topic) => ({ id: `own-${topic}`, topic, kind: "follow" }) as const
      ),
      ...host.options.changes,
    ];
    let rig = host
      .start()
      .answer("list", { ...STORED, list: before })
      .answer("mail", page());
    host.saveAll(rig);
    host.change(rig, [follow]);
    rig.answer("list", {
      ...STORED,
      list: { ...before, list_seq: 90211n, topics: ["T", "U", "B"] },
    });
    const mail = { ...known(), list_seq: 90180n };
    const goOn = (step: () => unknown) => {
      if (left === 0) return;
      left -= 1;
      step();
    };
    goOn(() =>
      rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run()
    );
    goOn(() => rig.answer("list", { status: "changed", context_id: "c", list: lower }));
    while (left > 0 && rig.state.saving !== undefined) goOn(() => host.save(rig));
    goOn(() => host.whole(rig, topics()));
    while (left > 0 && rig.state.saving !== undefined) goOn(() => host.save(rig));
    if (left > 0) steps = stop - left;
    rig = host.start();
    let standing: SessionList = lower;
    for (let calls = 0; calls < 8; calls += 1) {
      standing = serve(rig, standing);
      if (rig.state.whole !== undefined) host.whole(rig, topics());
      host.saveAll(rig);
    }
    expect([stop, standing.topics.includes("B")]).toEqual([stop, true]);
    expect(host.options.savedList?.topics).toContain("B");
    expect(host.saved.filter(({ answered }) => answered.includes("3"))).toHaveLength(1);
  }
  expect(steps).toBeGreaterThan(4);
});

test("LO3 and rule 13: a live copy of another log restarts no whole list that is out, and one read follows its answer", () => {
  const host = new SessionRecord({ changes: [], isNew: false, savedList: base });
  const rig = host
    .start()
    .answer("list", { ...STORED, list: { ...list, list_seq: 90211n, topics: ["T", "U"] } })
    .answer("mail", page());
  host.saveAll(rig);
  const mail = { ...known(), list_seq: null };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
  rig.answer("list", { status: "no_list", last_write: null });
  host.saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { whole: true, add: ["T", "U"] } });
  const lists = rig.calls("list").length;
  const live = { mailbox_id: "m1", copy: { ...copy(1), log_id: "l2", list_seq: 3n } };
  rig.event({ kind: "live", own: true, live }).run();
  expect(rig.calls("list")).toHaveLength(lists);
  const winner = { ...list, log_id: "l2", list_seq: 4n, topics: ["T", "U"] };
  rig.answer("list", { ...STORED, list: winner });
  host.saveAll(rig);
  expect(rig.calls("list")).toHaveLength(lists);
  expect(rig.acts.filter(({ kind }) => kind === "whole")).toEqual([]);
  expect(host.options.savedList?.at).toEqual({ logId: "l2", listSeq: 4n, write: list.write });
  rig.answer("mail", page([copy(1)]));
  expect(messages(rig)).toEqual(["m1"]);
});

test.each([
  ["the present rights keep it for a page", false, []],
  ["new rights begin anew with the list that they store", true, ["m1"]],
])("LO11: a live copy that names a lower list of the program's own: %s", (_name, isNew, given) => {
  const host = new SessionRecord({ changes: [], isNew: false, savedList: base });
  const rig = host
    .start()
    .answer("list", { ...STORED, list: { ...list, list_seq: 90211n, topics: ["T", "U"] } })
    .answer("mail", page());
  host.saveAll(rig);
  const mail = { ...known(), list_seq: null };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
  rig.answer("list", { status: "no_list", last_write: null });
  host.saveAll(rig);
  const own = { ...STORED, list: { ...lower, topics: ["T", "U"] } };
  rig.answer("list", own).answer("mail", page());
  host.saveAll(rig);
  if (isNew) {
    rig.event({ kind: "rights" }).event({ kind: "up" }).run();
    rig.answer("list", own).answer("mail", page());
  }
  const live = { mailbox_id: "m1", copy: { ...copy(1), list_seq: 90180n } };
  const reads = rig.calls("mail").length;
  rig.event({ kind: "live", own: true, live }).run();
  expect(messages(rig)).toEqual(given);
  expect(rig.calls("mail")).toHaveLength(reads + (isNew ? 0 : 1));
  if (!isNew) rig.answer("mail", page([copy(1)]));
  expect(messages(rig)).toEqual(["m1"]);
});
