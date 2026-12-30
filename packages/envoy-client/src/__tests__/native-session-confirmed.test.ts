import { expect, test } from "bun:test";
import { hexId } from "../../test/native/hex-id";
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
import { changed, wish } from "../../test/native/session-rights-bench";
import { heartbeatFence, status } from "../native/session";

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

test("confirmed H1: stored is not confirmation and a heartbeat uses its send time", () => {
  const rig = running();
  expect(times(rig)).toEqual([undefined, undefined]);
  beat(rig, 100, 400);
  expect(times(rig)).toEqual([100, 100]);
});

test("confirmed H2: gaps and unread lists confirm neither clock", () => {
  const rig = running();
  beat(rig, 100, 200);
  beat(rig, 300, 400, { ...known(), gaps: true });
  expect(times(rig)).toEqual([100, 100]);
  beat(rig, 500, 600, { ...known(), list_read: false });
  expect(times(rig)).toEqual([100, 100]);
});

test("confirmed H3: only the number of the saved list confirms, whoever stored that list", () => {
  const rig = running();
  beat(rig, 100, 200, { ...known(), list_seq: 2n });
  expect(times(rig)).toEqual([undefined, undefined]);
  rig.answer("list", changed(2n));
  saveAll(rig);
  beat(rig, 300, 400, { ...known(), list_seq: 2n });
  expect(times(rig)).toEqual([300, 300]);
});

test("HB11.3 and LO14.1: the number of the saved list with another write confirms neither clock", () => {
  const rig = running();
  beat(rig, 100, 200);
  beat(rig, 300, 400, { ...known(), list_write: hexId("another list") });
  expect(times(rig)).toEqual([100, 100]);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 1n, write: list.write } },
  });
});

test("confirmed H4: a pending list or loss save holds both clocks but not mail", () => {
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

test("confirmed H5: mail that the host does not have holds only nothingMissingAt", () => {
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

test("confirmed H6: older answers cannot move confirmation backwards", () => {
  const rig = running();
  const older = heartbeatFence(rig.state, 10);
  beat(rig, 30, 40);
  rig.now = 50;
  rig.event({ kind: "heartbeat", fence: older, mail: known() }).run();
  expect(times(rig)).toEqual([30, 30]);
});

test("confirmed H7: a confirmed heartbeat supplies the next loss start", () => {
  const rig = running();
  beat(rig, 100, 200);
  rig.event(wish).run();
  const other = { status: "changed", context_id: under.context_id, lacks };
  rig.answer("list", { ...other, list: { ...list, list_seq: 2n } });
  expect(rig.state.follows.news.at(-1)?.news.notices).toEqual([
    { kind: "project-back", project: "ACME", since: 100, until: 200 },
  ]);
});

test("confirmed H8: a heartbeat sent before the newest list was answered confirms nothing", () => {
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

test("confirmed H9: after a restart mail that was handled before is nothing missing", () => {
  const rig = new Rig().start().answer("mail", page([], 5n));
  saveAll(rig);
  beat(rig, 10, 20, known(5n));
  expect(times(rig)).toEqual([10, 10]);
});

test("confirmed H10: a late answer does not cover what a newer one showed missing", () => {
  const rig = running();
  const older = heartbeatFence(rig.state, 10);
  beat(rig, 30, 40, known(1n));
  expect(times(rig)).toEqual([30, undefined]);
  rig.answer("mail", page([copy(1)]));
  rig.event({ kind: "heartbeat", fence: older, mail: known() }).run();
  expect(times(rig)).toEqual([30, 10]);
});

test("confirmed H11: a list that waits for the host's topics holds both clocks, since what it left out is not saved", () => {
  const rig = new Rig().event({ kind: "up" }).run();
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 9n } }).answer("mail", page());
  saveAll(rig);
  beat(rig, 10, 20, { ...known(), list_seq: 9n });
  beat(rig, 25, 26, { ...known(), list_seq: 3n });
  const lower = { status: "changed", context_id: under.context_id, lacks };
  rig.answer("list", { ...lower, list: { ...list, list_seq: 3n } });
  beat(rig, 30, 40, { ...known(), list_seq: 9n });
  expect(times(rig)).toEqual([10, 10]);
  rig.event({ kind: "whole", words: [] }).run();
  expect(rig.state.follows.news.at(-1)?.news.notices).toEqual([
    { kind: "project-back", project: "ACME", since: 10, until: 26 },
  ]);
  saveAll(rig);
  beat(rig, 50, 60, { ...known(), list_seq: 3n });
  expect(times(rig)).toEqual([50, 50]);
});
