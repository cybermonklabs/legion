import { expect, test } from "bun:test";
import { copy, list, page, Rig, session } from "./native-session.test";
import {
  ack,
  currentReceipt,
  gap,
  giveGap,
  idle,
  messages,
  reconnect,
} from "./native-session-cases.test";
import { saves, withOptions } from "./native-session-topics.test";

const STORED = { status: "stored", list, added: [], refused: [] };
const MINUTE = 60_000;

test("RC5: a copy put off before the new first page does not let the owed receipt go", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(6)]));
  ack(rig.word("m5", "handled"));
  const before = rig.calls("receipt").length;
  rig.event({ kind: "down" }).event({ kind: "up" }).word("m6", "not-now").advance(5000);
  expect(rig.calls("receipt")).toHaveLength(before);
  rig.answer("mail", page([copy(4), copy(6)]));
  expect(messages(rig)).toEqual(["m5", "m6", "m4", "m6"]);
  rig.word("m6", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq ?? 0n).toBeLessThan(6n);
});

test("RI5: a live copy on the old connection is dropped while the new rights' one is dialled", () => {
  const rig = idle().event({ kind: "rights" }).run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  rig.advance(MINUTE);
  expect(messages(rig)).toEqual([]);
  rig.event({ kind: "up" }).run().answer("list", STORED).answer("mail", page([], 1n));
  expect(messages(rig)).toEqual([]);
});

for (const isPutOff of [false, true]) {
  test(`RI8: of twenty copies the page of the new rights alone decides what follows the sixteen${isPutOff ? ", also for one put off before" : ""}`, () => {
    const all = Array.from({ length: 20 }, (_, n) => copy(n + 1));
    const rig = new Rig().start().answer("mail", page(all));
    expect(messages(rig)).toHaveLength(16);
    if (isPutOff) rig.word("m16", "not-now");
    rig.event({ kind: "rights" }).event({ kind: "up" }).run().answer("list", STORED);
    const hidden = isPutOff ? ["m16", "m18"] : ["m17", "m18"];
    rig.answer("mail", page(all.filter(({ message_id }) => !hidden.includes(message_id)), 20n));
    const given = messages(rig).length;
    for (let seq = 1; seq <= 15; seq++) rig.word(`m${seq}`, "handled");
    rig.advance(5000);
    const after = isPutOff ? ["m17", "m19", "m20"] : ["m19", "m20"];
    expect(messages(rig).slice(16)).toEqual(after);
    expect(given).toBeLessThanOrEqual(17);
  });
}

test("LO8: a live copy of the new log is receipted beside the old log's own place", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(6)]));
  const l2 = { ...list, log_id: "l2", list_seq: 3n };
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(7, { log_id: "l2", log_seq: 3n, list_seq: 3n }) } }).run();
  rig.answer("list", { ...STORED, list: l2 });
  const seven = copy(7, { log_id: "l2", log_seq: 3n, list_seq: 3n });
  rig.answer("mail", page([copy(5), copy(6), seven], 7n, { log_id: "l2", through: new Map([[session, { seq: 7n, log_seq: 3n, log_id: "l2" }]]) }));
  expect(messages(rig)).toEqual(["m5", "m6", "m7"]);
  rig.word("m5", "handled");
  expect(currentReceipt(rig).places.get(session)).toEqual({ seq: 5n, log_seq: 50n, log_id: "l1" });
  ack(rig);
  rig.word("m7", "handled");
  expect(currentReceipt(rig).handled).toMatchObject({ message_id: "m7", log_seq: 3n, log_id: "l2" });
  ack(rig);
  rig.word("m6", "handled");
  expect(currentReceipt(rig).places.get(session)).toEqual({ seq: 7n, log_seq: 3n, log_id: "l2" });
});

test("NF1: one unreadable copy among four is refused alone and the other three reach the host", () => {
  const bad = copy(2, { kind: "unreadable", word: "message", fault: "publisher" });
  const rig = new Rig().start().answer("mail", page([copy(1), bad, copy(3), copy(4)]));
  expect(messages(rig)).toEqual(["m1", "m3", "m4"]);
  const word = rig.given().find((act) => act.kind === "give" && act.item.kind === "unreadable");
  if (word?.kind !== "give") throw new Error("no word about the unreadable copy");
  expect(rig.calls("refuse")).toHaveLength(0);
  rig.event({ kind: "word", call: word.call, word: "handled" }).run();
  expect(rig.calls("refuse")).toHaveLength(1);
  expect(rig.last("refuse").request).toMatchObject({ request: { seq: 2n, reason: { kind: "unreadable" } } });
});

for (const isCrashed of [false, true]) {
  test(`FO5: a remembered list goes out after its mark is saved, and its gap says the follows slept${isCrashed ? ", also after a crash" : ""}`, () => {
    const savedList = { at: { logId: "l1", listSeq: 1n }, topics: ["T"] };
    const whole = { ...list, topics: ["T"] };
    let rig = withOptions({ isNew: false, changes: [], savedList }).event({ kind: "up" }).run();
    rig.answer("list", { status: "no_list" });
    const mark = saves(rig).at(-1);
    if (mark?.kind !== "save") throw new Error("the mark is not saved");
    expect(mark.news.listWasAsked).toBe(true);
    expect(rig.calls("list")).toHaveLength(1);
    rig.event({ kind: "saved", id: mark.id }).run();
    expect(rig.last("list").request).toMatchObject({ request: { whole: true, add: ["T"] } });
    rig.answer("list", { ...STORED, list: whole });
    if (isCrashed) {
      rig = withOptions({ isNew: false, changes: [], savedList, listWasAsked: true });
      rig.event({ kind: "up" }).run().answer("list", { ...STORED, list: whole });
    }
    rig.answer("mail", page([], 0n, { gaps: [gap()] }));
    expect(rig.given()[0]).toMatchObject({ item: { kind: "gap", followsSlept: true } });
    giveGap(rig, "handled");
    reconnect(rig).answer("mail", page([], 0n));
    expect(rig.given()).toHaveLength(1);
  });
}

test("HB7: without rights an unanswered read does not count as standing mail", () => {
  const rig = new Rig().start().event({ kind: "no-rights" }).run();
  rig.advance(120_000);
  expect(rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")).toEqual([]);
});
