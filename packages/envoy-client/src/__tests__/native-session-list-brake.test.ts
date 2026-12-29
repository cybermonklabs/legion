import { expect, test } from "bun:test";
import { known, list, page, Rig, STORED, saveAll, under } from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

const own = { ...under, context_id: "a".repeat(64) };
const other = "b".repeat(64);

function contended(second = other): Rig {
  const rig = new Rig()
    .event({ kind: "up", under: own })
    .run()
    .answer("list", STORED)
    .answer("mail", page());
  saveAll(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), list_seq: 2n },
    })
    .run();
  rig.answer("list", { status: "changed", context_id: other, list: { ...list, list_seq: 2n } });
  rig.event({ kind: "signed-in-again" }).run();
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 3n } });
  saveAll(rig);
  rig
    .advance(1000)
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), list_seq: 4n },
    })
    .run();
  rig.answer("list", { status: "changed", context_id: second, list: { ...list, list_seq: 4n } });
  saveAll(rig);
  return rig;
}

test("S3 brake B1: an empty list waits ten minutes for the same two rights and is never dropped", () => {
  const rig = contended();
  expect(rig.acts.filter((act) => act.kind === "sign-in-again")).toHaveLength(1);
  const before = rig.calls("list").length;
  rig.advance(599_999);
  expect(rig.calls("list")).toHaveLength(before);
  rig.advance(600_000);
  expect(rig.acts.filter((act) => act.kind === "sign-in-again")).toHaveLength(2);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.calls("list")).toHaveLength(before + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, add: [], remove: [] },
  });
});

test("S3 brake B2: an agent change releases the brake but still waits for sign-in", () => {
  const rig = contended();
  const before = rig.calls("list").length;
  rig.event({ kind: "changes", changes: [{ id: "t", topic: "T", kind: "follow" }] }).run();
  expect(rig.acts.filter((act) => act.kind === "sign-in-again")).toHaveLength(2);
  expect(rig.calls("list")).toHaveLength(before);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.last("list").request).toMatchObject({ request: { add: [] } });
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 5n } });
  expect(rig.last("list").request).toMatchObject({ request: { add: ["T"] } });
});

test("S3 brake B3: a saved service word releases the brake", () => {
  const rig = contended();
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), list_seq: 4n, taken_off: new Map([["no_right", ["T"]]]) },
    })
    .run();
  saveAll(rig);
  expect(rig.acts.filter((act) => act.kind === "sign-in-again")).toHaveLength(2);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.last("list").request).toMatchObject({ request: { saved: ["T"] } });
});

test("S3 brake B4: a required replacement start releases the brake", () => {
  const rig = contended();
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), list_seq: 4n, replaces_wanted: true },
    })
    .run();
  expect(rig.acts.filter((act) => act.kind === "sign-in-again")).toHaveLength(2);
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
});

test("S3 brake B5: a postponed agent word releases nothing before its own retry time", () => {
  const rig = contended();
  rig
    .event({ kind: "changes", changes: [{ id: "t", topic: "T", kind: "follow" }] })
    .run()
    .event({ kind: "signed-in-again" })
    .run();
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 5n } });
  rig.answer("list", {
    ...STORED,
    list: { ...list, list_seq: 6n },
    later: { topics: ["T"], retry_after_ms: 20_000 },
  });
  saveAll(rig);
  rig
    .advance(2000)
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), list_seq: 7n },
    })
    .run();
  const signs = rig.acts.filter((act) => act.kind === "sign-in-again").length;
  rig.answer("list", { status: "changed", context_id: other, list: { ...list, list_seq: 7n } });
  rig.advance(20_999);
  expect(rig.acts.filter((act) => act.kind === "sign-in-again")).toHaveLength(signs);
  rig.advance(21_000);
  expect(rig.acts.filter((act) => act.kind === "sign-in-again")).toHaveLength(signs + 1);
});

test("S3 brake B6: the same two rights the other way round wait the same ten minutes", () => {
  const rig = contended();
  const next = { ...own, context_id: other };
  rig.event({ kind: "rights", under: next }).event({ kind: "up", under: next }).run();
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 5n } });
  saveAll(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), list_seq: 6n },
    })
    .run();
  const signs = rig.acts.filter((act) => act.kind === "sign-in-again").length;
  rig.answer("list", {
    status: "changed",
    context_id: own.context_id,
    list: { ...list, list_seq: 6n },
  });
  rig.advance(599_999);
  expect(rig.acts.filter((act) => act.kind === "sign-in-again")).toHaveLength(signs);
  rig.advance(600_000);
  expect(rig.acts.filter((act) => act.kind === "sign-in-again")).toHaveLength(signs + 1);
});

test("S3 brake B7: another two rights have a pause of their own", () => {
  const rig = contended("d".repeat(64));
  expect(rig.acts.filter((act) => act.kind === "sign-in-again")).toHaveLength(2);
});
