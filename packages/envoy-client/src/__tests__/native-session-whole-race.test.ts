import { expect, test } from "bun:test";
import { known, list, page, STORED } from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { heartbeatFence } from "../native/session";

const topic = { id: "host-t", topic: "T", kind: "follow" } as const;
const saved = { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] };
const winner = { ...list, log_id: "l2", list_seq: 3n, topics: ["U"] };
const changed = { status: "changed", context_id: "c", list: winner } as const;

for (const cut of ["before-topics", "before-list", "after-list"] as const) {
  test(`FO6 valid-baseline ${cut}: a crash keeps the old witness or its complete restoration notice`, () => {
    const host = new SessionRecord({ changes: [], isNew: false, savedList: saved });
    let rig = host
      .start()
      .answer("list", { ...STORED, list: { ...list, list_seq: 10n, topics: ["T"] } })
      .answer("mail", page());
    host.saveAll(rig);
    rig
      .event({
        kind: "heartbeat",
        fence: heartbeatFence(rig.state, rig.now),
        mail: { ...known(), log_id: "l2", list_seq: null },
      })
      .run();
    rig.answer("list", { status: "no_list", last_write: null });
    expect(rig.last("list").request).toMatchObject({ request: { base: null, whole: false } });
    if (cut !== "before-topics") {
      host.whole(rig, [topic]);
      rig.answer("list", changed);
      expect(rig.state.follows.news.at(-1)?.news).toMatchObject({
        takenOn: [
          { topic: "U", reason: "changed_elsewhere" },
          { topic: "T", reason: "changed_elsewhere" },
        ],
        takenOff: [],
      });
      if (cut === "after-list") host.saveAll(rig);
    }
    expect(host.options.savedList?.at).toEqual(
      cut === "after-list" ? { logId: "l2", listSeq: 3n, write: list.write } : saved.at
    );
    rig = host.start();
    if (cut !== "after-list") {
      rig.answer("list", { status: "no_list", last_write: null });
      host.saveAll(rig);
      rig.answer("list", changed);
      expect(rig.state.whole).toBeDefined();
      host.whole(rig, [topic]);
      host.saveAll(rig);
    }
    expect(rig.last("list").request).toMatchObject({
      request: { start: true, whole: false, add: [] },
    });
    rig.answer("list", { ...STORED, list: { ...winner, list_seq: 4n } });
    host.saveAll(rig);
    expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
    rig.answer("list", { ...STORED, list: { ...winner, list_seq: 5n, topics: ["U", "T"] } });
    host.saveAll(rig);
    expect(host.options.changes).toEqual([]);
    expect(host.told()).toEqual({ on: ["U", "T"], off: [] });
  });
}

for (const cut of ["before-topics", "before-topics-raced", "before-list", "after-list"] as const) {
  test(`FO6 no-baseline ${cut}: a crash retains the host wish without a restoration notice`, () => {
    const host = new SessionRecord({ changes: [], isNew: false });
    let rig = host.start().answer("list", { status: "no_list", last_write: null });
    host.saveAll(rig);
    if (!cut.startsWith("before-topics")) {
      host.whole(rig, [topic]);
      rig.answer("list", changed);
      if (cut === "after-list") host.saveAll(rig);
    }
    rig = host.start();
    if (cut === "before-topics") {
      rig.answer("list", { status: "no_list", last_write: null });
      host.whole(rig, [topic]);
    }
    rig.answer("list", changed);
    if (cut === "before-topics-raced" || cut === "before-list") host.whole(rig, [topic]);
    host.saveAll(rig);
    rig.answer("list", { ...STORED, list: { ...winner, list_seq: 4n } });
    host.saveAll(rig);
    expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
    expect(host.told().on.filter((name) => name === "T")).toEqual([]);
    expect(host.told().off).toEqual([]);
    rig.answer("list", { ...STORED, list: { ...winner, list_seq: 5n, topics: ["U", "T"] } });
    host.saveAll(rig);
    expect(host.options.changes).toEqual([]);
  });
}

test("FO6.15: a completed different-log restoration save survives a crash before display", () => {
  const host = new SessionRecord({
    changes: [],
    isNew: false,
    savedList: saved,
    listWasAsked: true,
  });
  let rig = host.start().answer("list", changed);
  host.whole(rig, [topic]);
  host.saveAll(rig);
  expect(host.options.savedList?.at).toEqual({ logId: "l2", listSeq: 3n, write: list.write });
  rig = host.start().answer("list", { ...STORED, list: { ...winner, list_seq: 4n } });
  host.saveAll(rig);
  rig.answer("list", { ...STORED, list: { ...winner, list_seq: 5n, topics: ["U", "T"] } });
  host.saveAll(rig);
  expect(host.told()).toEqual({ on: ["U", "T"], off: [] });
  expect(host.options.changes).toEqual([]);
});
