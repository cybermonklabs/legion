import { expect, test } from "bun:test";
import { ack, gap, known, list, page, STORED } from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { heartbeatFence } from "../native/session";

const follow = { id: "t", topic: "T", kind: "follow" } as const;

test("FO4: a rolled-back smaller saved list adopts all the service's standing topics", () => {
  const host = new SessionRecord({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 10n }, topics: ["T"] },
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

test("FO5: the completed whole-list save keeps its mark and topics until the restarted page gap is saved", () => {
  const host = new SessionRecord({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 10n }, topics: ["T"] },
  });
  let rig = host.start().answer("list", { status: "no_list" });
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
  expect(host.options.listWasAsked).toBe(false);
  ack(rig);
  ack(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), list_seq: 12n, gaps: true },
    })
    .run();
  rig.answer("mail", page([], 0n, { gaps: [gap(20)] }));
  expect(rig.given().at(-1)?.item).toEqual({ kind: "gap", gap: gap(20) });
});

test("FO6: without a comparison baseline a failing list save does not hold the pending host wish", () => {
  const host = new SessionRecord({ changes: [], isNew: false });
  let rig = host.start().answer("list", { status: "no_list" });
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
  const rig = host.start().answer("list", { status: "no_list" });
  host.whole(rig, [follow]);
  const whole = rig.last("list");
  rig.advance(5000);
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
      fence: heartbeatFence(rig.state),
      mail: { ...known(), list_seq: null },
    })
    .run();
  expect(rig.last("list").request).toMatchObject({ request: { new_session: false, whole: false } });
  rig.answer("list", { status: "no_list" });
  host.saveAll(rig);
  expect(rig.last("list").request).toMatchObject({
    request: { new_session: false, start: true, whole: true },
  });
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 3n, topics: ["T"] } });
  host.saveAll(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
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
    savedList: { at: { logId: "l1", listSeq: 10n }, topics: ["T"] },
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
