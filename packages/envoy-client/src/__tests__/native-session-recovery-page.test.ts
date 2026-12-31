import { expect, test } from "bun:test";
import {
  ack,
  answerTo,
  copy,
  gap,
  known,
  list,
  messages,
  page,
  reconnect,
  STORED,
  saves,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { isHostAsked } from "../native/follows";
import { heartbeatFence } from "../native/session";

for (const at of ["marker-save", "host-callback", "list-save", "after-sign-in"] as const) {
  test(`FO29 ${at}: an ordinary page asked before no_list cannot end the recovery`, () => {
    const host = new SessionRecord({
      changes: [],
      isNew: false,
      savedList: { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] },
    });
    const rig = host
      .start()
      .answer("list", { ...STORED, list: { ...list, list_seq: 10n, topics: ["T"] } });
    host.saveAll(rig);
    const old = rig.last("mail");
    if (at === "host-callback") {
      rig
        .event({
          kind: "heartbeat",
          fence: heartbeatFence(rig.state, rig.now),
          mail: { ...known(), log_id: "l2", list_seq: null },
        })
        .run();
    } else {
      host.change(rig, [{ id: "u", topic: "U", kind: "follow" }]);
    }
    rig.answer("list", { status: "no_list", last_write: null });
    const loss = page([copy(1)], 1n, { gaps: [gap()] });
    const answerOld = () =>
      rig
        .event({ kind: "answer", call: old.call, answer: { request_id: "old", result: loss } })
        .run();
    const before = rig.calls("receipt").length;
    if (at === "marker-save" || at === "host-callback") answerOld();
    if (at !== "host-callback") host.saveAll(rig);
    if (at === "host-callback") host.whole(rig, [{ id: "t", topic: "T", kind: "follow" }]);
    rig.answer("list", {
      status: "changed",
      context_id: "c",
      list: { ...list, log_id: "l2", list_seq: 3n },
    });
    if (at !== "host-callback") host.whole(rig, [{ id: "t", topic: "T", kind: "follow" }]);
    if (at === "list-save") answerOld();
    expect(rig.given()).toEqual([]);
    expect(rig.state.follows.listWasAsked).toBe(true);
    expect(rig.calls("receipt")).toHaveLength(before);
    host.saveAll(rig);
    rig.answer("list", { ...STORED, list: { ...list, log_id: "l2", list_seq: 4n } });
    if (at === "after-sign-in") answerOld();
    expect(rig.given()).toEqual([]);
    expect(rig.state.follows.listWasAsked).toBe(true);
    expect(rig.calls("receipt")).toHaveLength(before);
    rig.answer("mail", loss);
    expect(rig.given()[0]?.item).toMatchObject({ kind: "gap", followsSlept: true });
    host.saveGap(rig);
    expect(messages(rig)).toEqual(["m1"]);
    expect(saves(rig).filter(({ news }) => news.listAskIsOver)).toEqual([]);
  });
}

for (const [when, reads] of [
  ["before the new one", [61_000]],
  ["after the new one", [6_000]],
  ["never", [6_000]],
] as const)
  test(`FO5: an older read that is still out when the recovery's sign-in is stored holds the new one until its page or its pause: its page comes ${when}`, () => {
    const listed = { ...STORED, list: { ...list, list_seq: 10n, topics: ["T"] } };
    const savedList = { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] };
    const host = new SessionRecord({ changes: [], isNew: false, savedList });
    const rig = host.start().answer("list", listed);
    host.saveAll(rig);
    rig.answer("mail", page([copy(1), copy(2)]));
    ack(rig.word("m1", "handled").word("m2", "handled")).advance(1_000);
    reconnect(rig).answer("list", listed);
    host.saveAll(rig);
    const old = rig.last("mail");
    host.change(rig, [{ id: "u", topic: "U", kind: "follow" }]);
    rig.answer("list", { status: "no_list", last_write: null });
    host.saveAll(rig);
    rig.answer("list", { ...STORED, list: { ...list, list_seq: 11n, topics: ["T"] } });
    host.saveAll(rig);
    const answerOld = () =>
      answerTo(rig, old, { result: page([], 1n, { retry_after_ms: 60_000 }) });
    if (when === "before the new one") answerOld();
    const at: number[] = [];
    for (let now = 1_000; at.length === 0 && now <= 70_000; now += 1_000) {
      const { length } = rig.calls("mail");
      if (rig.advance(now).calls("mail").length > length) at.push(now);
    }
    expect(at).toEqual([...reads]);
    rig.answer("mail", page([copy(3)]));
    if (when === "after the new one") answerOld();
    host.saveAll(rig);
    expect(messages(rig)).toEqual(["m1", "m2", "m3"]);
    expect(rig.state.follows.listWasAsked).toBe(false);
    const { length } = rig.calls("mail");
    expect(rig.advance(rig.now + 50_000).calls("mail")).toHaveLength(length);
  });

test("FO30.5: a first normal page may finish a mark while a deferred-list save waits", () => {
  const host = new SessionRecord({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] },
  });
  const rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.saveAll(rig);
  rig.answer("list", {
    ...STORED,
    list: { ...list, list_seq: 11n, list_id: "defer" },
    later: { topics: ["T"], retry_after_ms: 30000 },
  });
  const id = rig.state.saving?.id;
  if (id === undefined) throw new Error("no list save");
  rig.event({ kind: "save-failed", id }).run();
  expect(rig.calls("mail")).toHaveLength(1);
  rig.answer("mail", page([copy(1)]));
  expect(messages(rig)).toEqual(["m1"]);
  expect(rig.state.follows.news.map(({ news }) => news.listAskIsOver)).toContain(true);
  expect(rig.state.saving?.id).toBe(id);
  host.saveAll(rig);
  expect(host.options.listWasAsked).toBe(false);
  expect(host.options.changes).toEqual([{ id: "defer/T", topic: "T", kind: "follow" }]);
});

for (const request of ["change", "saved"] as const) {
  test(`FO30 ${request}: a stale mark does not make an ordinary different-log answer restore topics`, () => {
    const taken_off = new Map([["closed", ["X"]]]);
    const host = new SessionRecord({
      changes: [],
      isNew: false,
      listWasAsked: true,
      savedList: { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] },
    });
    const rig = host
      .start()
      .answer("list", { ...STORED, list: { ...list, list_seq: 10n, topics: ["T"] } });
    host.saveAll(rig);
    rig.answer("mail", page([copy(1)], 1n, { gaps: [gap()] }));
    if (request === "change") host.change(rig, [{ id: "v", topic: "V", kind: "follow" }]);
    else {
      rig
        .event({
          kind: "heartbeat",
          fence: heartbeatFence(rig.state, rig.now),
          mail: { ...known(1n), list_seq: 10n, taken_off },
        })
        .run();
      host.saveAll(rig);
    }
    expect(rig.last("list").request).toMatchObject({ request: { start: false, whole: false } });
    rig.answer("list", {
      status: "changed",
      context_id: "c",
      list: {
        ...list,
        log_id: "l2",
        list_seq: 3n,
        ...(request === "saved" ? { taken_off } : {}),
      },
    });
    expect(rig.acts.filter(({ kind }) => kind === "whole")).toHaveLength(0);
    expect(isHostAsked(rig.state.follows)).toBe(false);
    expect(rig.state.follows.news.flatMap(({ news }) => news.takenOn)).toEqual([]);
    expect(rig.state.follows.news.flatMap(({ news }) => news.takenOff)).toEqual([
      { topic: "T", reason: "changed_elsewhere" },
    ]);
    host.saveAll(rig);
    expect(rig.last("list").request).toMatchObject({
      request: {
        start: true,
        whole: false,
        base: { log_id: "l2", list_seq: 3n },
        add: [],
        saved: request === "saved" ? ["X"] : [],
      },
    });
    const signIn = rig.last("list").call;
    rig.answer("list", { ...STORED, list: { ...list, log_id: "l2", list_seq: 4n } });
    host.saveAll(rig);
    if (request === "change")
      expect(rig.last("list").request).toMatchObject({
        request: { start: false, whole: false, add: ["V"], saved: [] },
      });
    else {
      expect(rig.last("list").call).toBe(signIn);
      expect(rig.state.follows.saved.size).toBe(0);
    }
  });
}
