import { expect, test } from "bun:test";
import { hexId } from "../../test/native/hex-id";
import {
  ack,
  answerTo,
  comes,
  copy,
  known,
  list,
  messages,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  session,
  under,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { changed, stored, wish } from "../../test/native/session-rights-bench";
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

test("confirmed H28: a list that is too large changes nothing, so a heartbeat from before that answer confirms both", () => {
  for (const isSplit of [false, true]) {
    const rig = running();
    const other = { id: "y", topic: "U", kind: "follow" } as const;
    rig.event({ kind: "changes", changes: [...wish.changes, ...(isSplit ? [other] : [])] }).run();
    const before = heartbeatFence(rig.state, 10);
    answerTo(rig, rig.last("list"), { refusal: { code: "list_too_large" } });
    expect(rig.calls("list").length).toBe(isSplit ? 3 : 2);
    rig.event({ kind: "heartbeat", fence: before, mail: known() }).run();
    expect(times(rig)).toEqual([10, 10]);
  }
});

test("confirmed H9: after a restart mail that was handled before is nothing missing", () => {
  const rig = new Rig().start().answer("mail", page([], 5n));
  saveAll(rig);
  beat(rig, 10, 20, known(5n));
  expect(times(rig)).toEqual([10, 10]);
});

test("HB11: a program that handled its last message three weeks ago has both times of its newest heartbeat", () => {
  const rig = ack(comes(running(), copy(1)).word("m1", "handled"));
  beat(rig, 100, 200, known(1n));
  const sent = 21 * 24 * 3_600_000;
  beat(rig, sent, sent + 300, known(1n));
  expect(times(rig)).toEqual([sent, sent]);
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

test.each([
  ["a copy that was dropped", (rig: Rig) => comes(rig, copy(1))],
  [
    "one of which only the mailbox and the number can be read",
    (rig: Rig) =>
      rig.event({ kind: "live-unreadable", own: true, mailbox: { id: "m1", seq: 1n } }).run(),
  ],
])(
  "HB19 and confirmed H12: %s holds nothingMissingAt until a read has gone over it",
  (_, hears1) => {
    const rig = running();
    rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places: new Map() });
    beat(rig, 5, 6, known(2n));
    rig.answer("mail", page([copy(2)]));
    beat(rig, 10, 20, known(2n));
    expect(times(rig)).toEqual([10, 10]);
    hears1(rig);
    beat(rig, 30, 40, known(2n));
    expect(times(rig)).toEqual([30, 10]);
    rig.answer("mail", page([copy(1), copy(2)]));
    beat(rig, 50, 60, known(2n));
    expect(times(rig)).toEqual([50, 50]);
  }
);

test("confirmed H18: a message that came live and is open at the host holds neither clock", () => {
  const rig = running();
  beat(rig, 10, 20);
  comes(rig, copy(1));
  expect(messages(rig)).toEqual(["m1"]);
  beat(rig, 30, 40, known(1n));
  expect(times(rig)).toEqual([30, 30]);
  rig.word("m1", "not-now");
  beat(rig, 50, 60, known(1n));
  expect(times(rig)).toEqual([50, 30]);
});

test("confirmed H19: a higher number of an open message holds nothingMissingAt until a read has gone over what lies before it", () => {
  const rig = running();
  beat(rig, 10, 20);
  comes(rig, copy(1));
  comes(rig, copy(4, { message_id: "m1" }));
  beat(rig, 30, 40, known(1n));
  expect(times(rig)).toEqual([30, 10]);
  rig.answer("mail", page([copy(2), copy(4, { message_id: "m1" })], 4n));
  expect(messages(rig)).toEqual(["m1", "m2"]);
  beat(rig, 50, 60, known(4n));
  expect(times(rig)).toEqual([50, 50]);
});

test("confirmed H20: another message that is only dropped holds nothingMissingAt beside one that is open", () => {
  const rig = running();
  rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places: new Map() });
  comes(rig, copy(2, { before: 0n }));
  expect(messages(rig)).toEqual(["m2"]);
  beat(rig, 10, 20, known(2n));
  expect(times(rig)).toEqual([10, 10]);
  comes(rig, copy(1));
  beat(rig, 30, 40, known(2n));
  expect(times(rig)).toEqual([30, 10]);
});

const other = { mailbox_id: "m2" };

test("confirmed H21: a number that came before the move to its mailbox holds nothingMissingAt until a page has come, and only a heartbeat from after that page moves it on", () => {
  const rig = running();
  beat(rig, 10, 20);
  comes(rig, copy(7, { message_id: "early" }), "m2");
  expect(rig.state.mailbox.store).toBe("m2");
  const before = heartbeatFence(rig.state, 30);
  rig.answer("mail", page([copy(5)], 5n, other));
  const mail = { ...known(5n), ...other };
  rig.event({ kind: "heartbeat", fence: before, mail }).run();
  expect(times(rig)).toEqual([30, 10]);
  beat(rig, 50, 60, mail);
  expect(times(rig)).toEqual([50, 50]);
});

test("confirmed H22: a page whose read went out before that number came does not end it", () => {
  const rig = running();
  beat(rig, 10, 20);
  comes(rig, copy(1, { message_id: "way" }), "m2").answer("mail", page([], 1n, other));
  comes(rig, copy(1, { message_id: "back" }));
  const { call } = rig.last("mail");
  comes(rig, copy(7, { message_id: "early" }));
  answerTo(rig, { call }, { result: page([], 5n) });
  expect(rig.state.mailbox.store).toBe("m1");
  beat(rig, 30, 40, known(5n));
  expect(times(rig)).toEqual([30, 10]);
});

test("confirmed H23: a number of the present mailbox holds nothingMissingAt also after a page to a read that did not name it", () => {
  const rig = running();
  beat(rig, 10, 20);
  comes(rig, copy(1, { message_id: "way" }), "m2").answer("mail", page([], 1n, other));
  comes(rig, copy(1, { message_id: "back" })).answer("mail", page([], 5n));
  beat(rig, 30, 40, known(5n));
  expect(times(rig)).toEqual([30, 30]);
  comes(rig, copy(7));
  comes(rig, copy(2, { message_id: "late" }), "m2").advance(rig.now + 5_000);
  expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
  rig.answer("mail", page([], 5n));
  expect(rig.state.mailbox).toMatchObject({ store: "m1", reading: "stands", hasMore: false });
  beat(rig, 6_000, 6_010, known(5n));
  expect(times(rig)).toEqual([6_000, 30]);
});

test("confirmed H24: a copy of a mailbox that was left holds nothingMissingAt of the present one no more", () => {
  const rig = running();
  beat(rig, 10, 20);
  comes(rig, copy(3)).answer("mail", page([], 0n, { more: true }));
  comes(rig, copy(1, { message_id: "way" }), "m2");
  rig.advance(rig.now + 5_000).answer("mail", page([], 1n, other));
  expect(rig.state.mailbox).toMatchObject({ store: "m2", dropped: [{ id: "m3", store: "m1" }] });
  beat(rig, 5_030, 5_040, { ...known(1n), ...other });
  expect(times(rig)).toEqual([5_030, 5_030]);
});

test("confirmed H25: a live gap entry above the library's number holds nothingMissingAt until a page has reached it, also where a heartbeat names an older newest", () => {
  const rig = running();
  beat(rig, 10, 20);
  const live = { mailbox_id: "m1", copy: { kind: "gap", session, seq: 3n } } as const;
  rig.event({ kind: "live", own: true, live }).run();
  beat(rig, 30, 40);
  expect(times(rig)).toEqual([30, 10]);
  rig.answer("mail", page([copy(1)]));
  beat(rig, 50, 60, known(1n));
  expect(times(rig)).toEqual([50, 10]);
  rig.advance(rig.now + 5_000).answer("mail", page([copy(2)], 3n));
  beat(rig, 6_000, 6_010, known(1n));
  expect(times(rig)).toEqual([6_000, 6_000]);
});

test("confirmed H26: a higher number of an open message that came while another mailbox was present holds nothingMissingAt until a heartbeat from after the next page", () => {
  const rig = running();
  beat(rig, 10, 20);
  comes(rig, copy(1));
  comes(rig, copy(1, { message_id: "way" }), "m2").answer("mail", page([], 1n, other));
  comes(rig, copy(7, { message_id: "m1" }));
  expect(rig.state.mailbox.store).toBe("m2");
  const before = heartbeatFence(rig.state, 30);
  rig.answer("mail", page([copy(1)], 5n));
  expect(rig.state.mailbox).toMatchObject({ store: "m1", reach: 0n });
  rig.event({ kind: "heartbeat", fence: before, mail: known(5n) }).run();
  expect(times(rig)).toEqual([30, 10]);
  beat(rig, 50, 60, known(5n));
  expect(times(rig)).toEqual([50, 50]);
});

test("confirmed H27: a number of a mailbox that was left and came back holds nothingMissingAt until a page has reached it", () => {
  const rig = running();
  beat(rig, 10, 20);
  comes(rig, copy(3)).answer("mail", page([], 0n, { more: true }));
  comes(rig, copy(1, { message_id: "way" }), "m2");
  rig.advance(rig.now + 5_000).answer("mail", page([], 1n, other));
  expect(rig.state.mailbox.store).toBe("m2");
  comes(rig, copy(1, { message_id: "back" })).answer("mail", page([], 2n));
  expect(rig.state.mailbox).toMatchObject({ store: "m1", reading: "stands", reach: 0n });
  beat(rig, 6_000, 6_010, known(2n));
  expect(times(rig)).toEqual([6_000, 10]);
  beat(rig, 6_020, 6_030, known(3n)).answer("mail", page([copy(3)]));
  beat(rig, 6_040, 6_050, known(3n));
  expect(times(rig)).toEqual([6_040, 6_040]);
});

test("confirmed H13: a list that waits for its save holds both clocks", () => {
  const rig = running();
  beat(rig, 10, 20);
  rig
    .event(wish)
    .run()
    .answer("list", stored(2n, ["T"]));
  beat(rig, 30, 40, { ...known(), list_seq: 2n });
  expect(times(rig)).toEqual([10, 10]);
  saveAll(rig);
  beat(rig, 50, 60, { ...known(), list_seq: 2n });
  expect(times(rig)).toEqual([50, 50]);
});

test("confirmed H14: a loss that no save holds yet holds both clocks", () => {
  const rig = running();
  beat(rig, 10, 20);
  beat(rig, 25, 26, { ...known(), list_seq: null });
  rig.answer("list", { status: "no_list", lacks });
  saveAll(rig);
  beat(rig, 30, 40);
  expect(rig.state.follows.news).toEqual([]);
  expect(times(rig)).toEqual([10, 10]);
});

test("confirmed H15: a record of losses that waits for its save alone holds both clocks", () => {
  const savedList = {
    at: { logId: "l1", listSeq: 1n, write: list.write },
    topics: [],
    leavesOut: [],
  };
  const options = { changes: [], isNew: false, savedList, projectRecord: "none" } as const;
  const host = new SessionRecord(options);
  const rig = host.start(0).answer("list", stored(1n)).answer("mail", page());
  expect(rig.state.follows.news[0]?.news).toMatchObject({ projectRecord: expect.anything() });
  expect(rig.state.follows.news[0]?.news.list).toBeUndefined();
  const before = times(rig);
  beat(rig, 30, 40);
  expect(times(rig)).toEqual(before);
  host.saveAll(rig);
  beat(rig, 50, 60);
  expect(times(rig)).toEqual([50, 50]);
});

test("confirmed H16: the same number under another log confirms neither clock, also before the first answer of a program", () => {
  const rig = running();
  beat(rig, 10, 20);
  beat(rig, 30, 40, { ...known(), log_id: "l2" });
  expect(times(rig)).toEqual([10, 10]);
  const savedList = { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: [] };
  const again = new SessionRecord({ changes: [], isNew: false, savedList }).start();
  beat(again, 30, 40, { ...known(), log_id: "l2" });
  expect(times(again)).toEqual([undefined, undefined]);
  beat(again, 50, 60);
  expect(times(again)).toEqual([50, undefined]);
});

test("confirmed H17: before the first page of a connection, and while a page says that there is more, only the list is confirmed", () => {
  const rig = running();
  beat(rig, 10, 20);
  reconnect(rig).answer("list", STORED);
  saveAll(rig);
  beat(rig, 30, 40);
  expect(times(rig)).toEqual([30, 10]);
  rig.answer("mail", page([copy(1)], 1n, { more: true }));
  beat(rig, 50, 60, known(1n));
  expect(times(rig)).toEqual([50, 10]);
  rig.answer("mail", page([], 1n));
  beat(rig, 70, 80, known(1n));
  expect(times(rig)).toEqual([70, 70]);
});
