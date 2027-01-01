import { expect, test } from "bun:test";
import {
  answerTo,
  beat,
  comes,
  copy,
  idle,
  known,
  messages,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  session,
} from "../../test/native/session-bench";
import { heartbeatMail } from "../native/session";

const reads = (rig: Rig): number => rig.calls("mail").length;
const asked = (rig: Rig) => rig.last("mail").request.request;

test("a page that ends below the reach of its read counts, and the next read goes at once", () => {
  const rig = beat(idle(), known(3n));
  const before = reads(rig);
  rig.answer("mail", page([copy(1)], 1n));
  expect(messages(rig)).toEqual(["m1"]);
  expect(reads(rig)).toBe(before + 1);
  expect(asked(rig)).toMatchObject({ after: new Map([[session, 1n]]), reach: 3n });
  rig.answer("mail", page([copy(2), copy(3)], 3n));
  expect(messages(rig)).toEqual(["m1", "m2", "m3"]);
  expect(rig.now).toBe(0);
});

test("the first page of a connection opens the live way, also where it ends below its reach", () => {
  const rig = beat(idle(), known(1n)).answer("mail", page([copy(1)], 1n));
  reconnect(rig);
  expect(asked(rig)).toMatchObject({ after: new Map(), reach: 1n });
  rig.answer("mail", page([], 0n)).answer("mail", page([copy(1)], 1n));
  comes(rig, copy(2));
  expect(messages(rig)).toEqual(["m1", "m2"]);
});

test("a page that ends below its reach and brings nothing further waits like a call without an answer", () => {
  const rig = beat(idle(), known(3n));
  const sent: number[] = [];
  for (let round = 0; round < 4; round += 1) {
    const before = reads(rig);
    rig.answer("mail", page([], 0n));
    while (reads(rig) === before) rig.advance(rig.at ?? Infinity);
    sent.push(rig.now);
  }
  expect(sent).toEqual([5_000, 15_000, 35_000, 65_000]);
  expect(messages(rig.answer("mail", page([copy(1), copy(2), copy(3)], 3n)))).toHaveLength(3);
});

test.each([
  ["says more", true],
  ["ends below its reach", false],
])("a place of another session is no step forward in a page that %s", (_, more) => {
  const rig = beat(idle(), known(1n));
  const other = { seq: 1n, log_seq: 10n, log_id: "l1" };
  const own = { seq: 0n, log_seq: 0n, log_id: "l1" };
  const through = new Map([
    [session, own],
    ["another session", other],
  ]);
  const sent: number[] = [];
  for (let round = 0; round < 3; round += 1) {
    const before = reads(rig);
    rig.answer("mail", page([], 0n, { through, more }));
    while (reads(rig) === before) rig.advance(rig.at ?? Infinity);
    sent.push(rig.now);
  }
  expect(sent).toEqual([5_000, 15_000, 35_000]);
});

test("a page that ends below its reach and names a wait keeps to that wait", () => {
  const rig = beat(idle(), known(3n));
  const before = reads(rig);
  rig.answer("mail", page([copy(1)], 1n, { retry_after_ms: 20_000 })).advance(19_999);
  expect(messages(rig)).toEqual(["m1"]);
  expect(reads(rig)).toBe(before);
  expect(reads(rig.advance(20_000))).toBe(before + 1);
});

test("a page that leaves out its own mailbox, with neither more nor a wait, cannot be read", () => {
  const rig = beat(idle(), known(3n));
  const before = reads(rig);
  rig.answer("mail", { ...page([copy(1)], 1n), through: new Map() }).advance(4_999);
  expect(messages(rig)).toEqual([]);
  expect(reads(rig)).toBe(before);
  expect(reads(rig.advance(5_000))).toBe(before + 1);
});

test("nothing counts of a page that names another mailbox than its read", () => {
  const rig = beat(idle(), known(3n));
  const before = reads(rig);
  const told = heartbeatMail(rig.state);
  rig.answer("mail", page([copy(1)], 3n, { mailbox_id: "m2" })).advance(4_999);
  expect(messages(rig)).toEqual([]);
  expect(heartbeatMail(rig.state)).toEqual(told);
  expect(reads(rig)).toBe(before);
  expect(reads(rig.advance(5_000))).toBe(before + 1);
  expect(asked(rig)).toMatchObject({ mailbox_id: "m1", reach: 3n });
});

test("other_mailbox counts for nothing where the read named none", () => {
  const rig = new Rig().event({ kind: "up" }).run().answer("list", STORED);
  saveAll(rig);
  expect(asked(rig)).toEqual({ after: new Map() });
  const other = { refusal: { code: "other_mailbox", mailbox_id: "m2" } };
  const sent: number[] = [];
  for (let round = 0; round < 3; round += 1) {
    const before = reads(rig);
    answerTo(rig, rig.last("mail"), other);
    while (reads(rig) === before) rig.advance(rig.at ?? Infinity);
    sent.push(rig.now);
  }
  expect(sent).toEqual([5_000, 15_000, 35_000]);
  expect(asked(rig)).toEqual({ after: new Map() });
});

test.each(["mail", "receipt", "refuse"] as const)(
  "other_mailbox counts for nothing where it names the mailbox that the call itself has named: %s",
  (verb) => {
    const rig = comes(idle(), copy(1)).word("m1", verb === "refuse" ? "never" : "handled");
    if (verb === "mail") beat(rig, known(3n));
    const before = rig.calls(verb).length;
    const told = heartbeatMail(rig.state);
    answerTo(rig, rig.last(verb), { refusal: { code: "other_mailbox", mailbox_id: "m1" } });
    expect(heartbeatMail(rig.advance(4_999).state)).toEqual(told);
    expect(rig.calls(verb)).toHaveLength(before);
    expect(rig.advance(5_000).calls(verb)).toHaveLength(before + 1);
  }
);
