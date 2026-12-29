import { expect, test } from "bun:test";
import {
  copy,
  known,
  list,
  page,
  Rig,
  STORED,
  saveAll,
  session,
  under,
} from "../../test/native/session-bench";
import { heartbeatFence, status } from "../native/session";

const wish = { kind: "changes", changes: [{ id: "x", topic: "T", kind: "follow" }] } as const;
const lacks = { projects: ["ACME"], others: false };

function running() {
  const rig = new Rig().start().answer("mail", page());
  saveAll(rig);
  return rig;
}

function beat(rig: Rig, sent: number, received: number, mail = known()) {
  const fence = heartbeatFence(rig.state, sent);
  rig.now = received;
  return rig.event({ kind: "heartbeat", fence, mail }).run();
}

function times(rig: Rig) {
  const { listConfirmedAt, nothingMissingAt } = status(rig.state);
  return [listConfirmedAt, nothingMissingAt.get(session)];
}

test("S3 confirmed H1: stored is not confirmation and a heartbeat uses its send time", () => {
  const rig = running();
  expect(times(rig)).toEqual([undefined, undefined]);
  beat(rig, 100, 400);
  expect(times(rig)).toEqual([100, 100]);
});

test("S3 confirmed H2: gaps and unread lists confirm neither clock", () => {
  const rig = running();
  beat(rig, 100, 200);
  beat(rig, 300, 400, { ...known(), gaps: true });
  expect(times(rig)).toEqual([100, 100]);
  beat(rig, 500, 600, { ...known(), list_read: false });
  expect(times(rig)).toEqual([100, 100]);
});

test("S3 confirmed H3: only the number of the saved list confirms, whoever stored that list", () => {
  const rig = running();
  beat(rig, 100, 200, { ...known(), list_seq: 2n });
  expect(times(rig)).toEqual([undefined, undefined]);
  const other = { status: "changed", context_id: "b".repeat(64), list: { ...list, list_seq: 2n } };
  rig.answer("list", other);
  saveAll(rig);
  beat(rig, 300, 400, { ...known(), list_seq: 2n });
  expect(times(rig)).toEqual([300, 300]);
});

test("S3 confirmed H4: a pending list or loss save holds both clocks but not mail", () => {
  const rig = running();
  beat(rig, 10, 20);
  rig.event(wish).run();
  const other = { status: "changed", context_id: under.context_id, lacks };
  rig.answer("list", { ...other, list: { ...list, list_seq: 2n } });
  beat(rig, 30, 40, { ...known(1n), list_seq: 2n });
  expect(times(rig)).toEqual([10, 10]);
  beat(rig, 45, 46, known(1n));
  expect(times(rig)).toEqual([10, 10]);
  expect(rig.last("mail").request).toMatchObject({ request: { reach: 1n } });
  rig.answer("mail", page([copy(1)]));
  saveAll(rig);
  beat(rig, 50, 60, { ...known(1n), list_seq: 2n });
  expect(times(rig)).toEqual([50, 50]);
});

test("S3 confirmed H5: mail that the host does not have holds only nothingMissingAt", () => {
  const rig = running();
  beat(rig, 10, 20);
  beat(rig, 30, 40, known(1n));
  expect(times(rig)).toEqual([30, 10]);
  rig.answer("mail", page([copy(1)]));
  beat(rig, 50, 60, known(1n));
  expect(times(rig)).toEqual([50, 50]);
  rig.word("m1", "not-now");
  beat(rig, 70, 80, known(1n));
  expect(times(rig)).toEqual([70, 50]);
});

test("S3 confirmed H6: older answers cannot move confirmation backwards", () => {
  const rig = running();
  const older = heartbeatFence(rig.state, 10);
  beat(rig, 30, 40);
  rig.now = 50;
  rig.event({ kind: "heartbeat", fence: older, mail: known() }).run();
  expect(times(rig)).toEqual([30, 30]);
});

test("S3 confirmed H7: a confirmed heartbeat supplies the next loss start", () => {
  const rig = running();
  beat(rig, 100, 200);
  rig.event(wish).run();
  const other = { status: "changed", context_id: under.context_id, lacks };
  rig.answer("list", { ...other, list: { ...list, list_seq: 2n } });
  expect(rig.state.follows.news.at(-1)?.news.notices).toEqual([
    { kind: "project-back", project: "ACME", since: 100, until: 200 },
  ]);
});

test("S3 confirmed H8: a heartbeat sent before the newest list was answered confirms nothing", () => {
  const rig = running();
  const before = heartbeatFence(rig.state, 10);
  rig
    .event(wish)
    .run()
    .answer("list", { ...STORED, list: { ...list, list_seq: 2n } });
  saveAll(rig);
  rig.event({ kind: "heartbeat", fence: before, mail: { ...known(), list_seq: 2n } }).run();
  expect(times(rig)).toEqual([undefined, undefined]);
});

test("S3 confirmed H9: after a restart mail that was handled before is nothing missing", () => {
  const rig = new Rig().start().answer("mail", page([], 5n));
  saveAll(rig);
  beat(rig, 10, 20, known(5n));
  expect(times(rig)).toEqual([10, 10]);
});

test("S3 confirmed H10: a late answer does not cover what a newer one showed missing", () => {
  const rig = running();
  const older = heartbeatFence(rig.state, 10);
  beat(rig, 30, 40, known(1n));
  expect(times(rig)).toEqual([30, undefined]);
  rig.answer("mail", page([copy(1)]));
  rig.event({ kind: "heartbeat", fence: older, mail: known() }).run();
  expect(times(rig)).toEqual([30, 10]);
});
