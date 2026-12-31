import { expect, test } from "bun:test";
import {
  ack,
  copy,
  currentReceipt,
  idle,
  known,
  type Rig,
  reconnect,
  saveAll,
  session,
} from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

type Beat = Partial<ReturnType<typeof known>>;

const beat = (rig: Rig, change: Beat): Rig =>
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(2n), ...change },
    })
    .run();

const open = (): Rig => {
  const rig = idle();
  for (const number of [1, 2])
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(number) } }).run();
  return rig;
};

const withoutList = (rig: Rig): Rig => {
  beat(rig, { list_seq: null }).answer("list", {
    status: "no_list",
    last_write: null,
  });
  saveAll(rig);
  return rig;
};

const SIGN_INS: readonly (readonly [string, (rig: Rig) => Rig])[] = [
  ["the whole list after no_list", withoutList],
  ["the sign-in under another log", (rig) => beat(rig, { log_id: "l2" })],
  ["the sign-in that replaces_wanted asks for", (rig) => beat(rig, { replaces_wanted: true })],
];

for (const [name, signsIn] of SIGN_INS) {
  test(`rule 5: a receipt goes at once while ${name} has no answer`, () => {
    const rig = signsIn(open());
    const lists = rig.calls("list").length;
    const receipts = rig.calls("receipt").length;
    expect(rig.last("list").request).toMatchObject({ request: { start: true } });
    rig.word("m1", "handled");
    expect(rig.calls("receipt")).toHaveLength(receipts + 1);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
    expect(currentReceipt(rig).log_id).toBe("l1");
    expect(rig.calls("list")).toHaveLength(lists);
  });

  test(`rule 8: a refusal goes at once while ${name} has no answer`, () => {
    const rig = signsIn(open());
    rig.word("m1", "never");
    expect(rig.calls("refuse")).toHaveLength(1);
    expect(rig.last("refuse").request).toMatchObject({ request: { seq: 1n } });
  });
}

test("rule 5: a receipt still waits for the first page of a connection whose list has no answer", () => {
  const rig = open();
  reconnect(rig);
  const before = rig.calls("receipt").length;
  rig.word("m1", "handled").word("m2", "never").advance(120_000);
  expect(rig.calls("receipt")).toHaveLength(before);
  expect(rig.calls("refuse")).toEqual([]);
});

test("rule 14: an end after no_list sends the receipt first and waits for its answer", () => {
  const rig = withoutList(open());
  const before = rig.calls("receipt").length;
  rig.event({ kind: "end", withinMs: 20_000 }).run();
  rig
    .word("m1", "handled")
    .word("m2", "handled")
    .answer("list", { status: "no_list", last_write: null });
  expect(rig.calls("receipt").length).toBeGreaterThan(before);
  expect(rig.acts.filter(({ kind }) => kind === "end-presence")).toEqual([]);
  ack(rig);
  ack(rig);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(2n);
  expect(rig.acts.filter(({ kind }) => kind === "end-presence")).toHaveLength(1);
});

test("rule 14: an end after no_list on a connection without a page waits for the open calls alone", () => {
  const rig = beat(open(), { list_seq: null });
  reconnect(rig).event({ kind: "end", withinMs: 20_000 }).run();
  const ends = () => rig.acts.filter(({ kind }) => kind === "end-presence").length;
  const receipts = rig.calls("receipt").length;
  rig.word("m1", "handled").answer("list", { status: "no_list", last_write: null, came_by: null });
  saveAll(rig);
  expect(ends()).toBe(0);
  rig.word("m2", "handled");
  expect(rig.calls("receipt")).toHaveLength(receipts);
  expect(ends()).toBe(1);
});

for (const last of ["receipt", "refusal"] as const)
  test(`EN6, second run: an end after no_list waits for the answers to the receipt and to the refusal, the ${last}'s last`, () => {
    const rig = withoutList(open());
    const ends = () => rig.acts.filter(({ kind }) => kind === "end-presence").length;
    const receipts = rig.calls("receipt").length;
    rig.word("m1", "handled").word("m2", "never");
    expect(rig.calls("receipt")).toHaveLength(receipts + 1);
    expect(rig.calls("refuse")).toHaveLength(1);
    rig
      .event({ kind: "end", withinMs: 20_000 })
      .run()
      .answer("list", { status: "no_list", last_write: null });
    expect(ends()).toBe(0);
    if (last === "refusal") ack(rig);
    else rig.answer("refuse", { status: "refused" });
    expect(ends()).toBe(0);
    if (last === "refusal") rig.answer("refuse", { status: "refused" });
    else ack(rig);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(2n);
    expect(ends()).toBe(0);
    ack(rig);
    expect(ends()).toBe(1);
    expect(rig.now).toBe(0);
  });

test("EN6, third run: an end after no_list, on a connection that has had no page, owes no receipt for what was handled before it", () => {
  const rig = open();
  const ends = () => rig.acts.filter(({ kind }) => kind === "end-presence").length;
  const receipts = rig.calls("receipt").length;
  const [first] = rig.given();
  if (first === undefined) throw new Error("message 1 was not given");
  rig.event({ kind: "word", call: first.call, word: "handled" });
  beat(reconnect(rig), { list_seq: null }).answer("list", { status: "no_list", last_write: null });
  expect(rig.last("list").request).toMatchObject({ request: { whole: false } });
  const [lists, reads] = [rig.calls("list").length, rig.calls("mail").length];
  rig.event({ kind: "end", withinMs: 20_000 }).run();
  saveAll(rig);
  expect(rig.state.mailbox.reading).toBe("none");
  expect(ends()).toBe(0);
  rig.advance(1_000).word("m2", "handled");
  expect(ends()).toBe(1);
  expect(rig.calls("mail")).toHaveLength(reads);
  expect(rig.calls("receipt")).toHaveLength(receipts);
  expect(rig.calls("list").slice(lists)).toMatchObject([
    { request: { request: { end: true, list_id: "list1" } } },
  ]);
});
