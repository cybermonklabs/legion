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
import { heartbeatFence, hasEnded } from "../native/session";

type Beat = Partial<ReturnType<typeof known>>;

const beat = (rig: Rig, change: Beat): Rig =>
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(2n), ...change },
    })
    .run();

const open = (): Rig => {
  const rig = idle();
  for (const number of [1, 2])
    rig
      .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(number) } })
      .run();
  return rig;
};

const withoutList = (rig: Rig): Rig => {
  beat(rig, { list_seq: null }).answer("list", {
    status: "no_list",
    last_write: null,
    came_by: null,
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
  rig.word("m1", "handled").word("m2", "handled").answer("list", { status: "no_list" });
  expect(rig.calls("receipt").length).toBeGreaterThan(before);
  expect(rig.acts.filter(({ kind }) => kind === "end-presence")).toEqual([]);
  ack(rig);
  ack(rig);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(2n);
  expect(rig.acts.filter(({ kind }) => kind === "end-presence")).toHaveLength(1);
});

test("rule 14: an end after no_list on a connection without a page waits for the open calls alone", () => {
  const rig = open();
  rig.word("m1", "handled");
  reconnect(rig).answer("list", { status: "no_list", last_write: null, came_by: null });
  const lists = rig.calls("list").length;
  rig.event({ kind: "end", withinMs: 20_000 }).run();
  expect(rig.acts.filter(({ kind }) => kind === "end-presence")).toEqual([]);
  rig.word("m2", "handled");
  expect(rig.acts.filter(({ kind }) => kind === "end-presence")).toHaveLength(1);
  expect(rig.calls("mail").length + rig.calls("list").length).toBeGreaterThan(lists);
  expect(hasEnded(rig.state, rig.now)).toBe(false);
});
