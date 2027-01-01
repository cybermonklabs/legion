import { expect, test } from "bun:test";
import {
  ack,
  beat,
  comes,
  copy,
  currentReceipt,
  idle,
  known,
  list,
  messages,
  moves,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  session,
  textOf,
} from "../../test/native/session-bench";
import { heartbeatFence, heartbeatMail, status } from "../native/session";
import type { SessionEvent } from "../native/session-state";

const unreadable = (id: string, seq: bigint, own = true): SessionEvent => ({
  kind: "live-unreadable",
  mailbox: { id, seq },
  own,
});
const unchanged = (rig: Rig, event: SessionEvent): void => {
  const [state, acts] = [textOf(rig.state), rig.acts.length];
  rig.event(event).run();
  expect(textOf(rig.state)).toBe(state);
  expect(rig.acts).toHaveLength(acts);
};
const comesOn = (connection: number): SessionEvent => ({
  kind: "live",
  own: true,
  live: { mailbox_id: "m1", copy: copy(1) },
  connection,
});

test("rule 2: what comes while the connection is down, from a former one or after the host's word to stop changes nothing", () => {
  const down = idle().event({ kind: "down" }).run();
  const stopped = new Rig().start().answer("mail", page([copy(7)]));
  stopped.event({ kind: "close", withinMs: 10_000 }).run();
  for (const rig of [down, stopped]) {
    unchanged(rig, { kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(8) } });
    unchanged(rig, unreadable("m1", 8n));
  }
  const rig = reconnect(idle());
  rig.answer("mail", page());
  const { connection } = heartbeatFence(rig.state, rig.now);
  unchanged(rig, comesOn(connection - 1));
  rig.event(comesOn(connection)).run();
  expect(messages(rig)).toEqual(["m1"]);
  expect(status(rig.state)).toMatchObject({ live: 1, dropped: 0 });
});

test("rule 2: a message that is open or refused and comes live again takes the number, and does not count as new", () => {
  const open = comes(idle(), copy(1));
  const refused = comes(idle(), copy(1)).word("m1", "never");
  for (const rig of [open, refused]) {
    comes(rig, copy(2, { message_id: "m1" }));
    comes(rig, copy(3));
    expect(messages(rig)).toEqual(["m1", "m3"]);
    expect(rig.calls("mail")).toHaveLength(1);
    expect(status(rig.state)).toMatchObject({ live: 2, dropped: 0 });
  }
});

test("LO1: a refused message that comes live in a new mailbox is refused there again without a host call", () => {
  const rig = comes(idle(), copy(1)).word("m1", "never");
  moves(rig, page([], 0n, { mailbox_id: "m2" }));
  expect(rig.calls("refuse")).toHaveLength(1);
  comes(rig, copy(1, { message_id: "m1" }), "m2");
  expect(rig.last("refuse").request).toMatchObject({ request: { mailbox_id: "m2", seq: 1n } });
  expect(messages(rig)).toEqual(["m1"]);
});

test("rule 2: a copy of another log that is not the session's own starts no sign-in", () => {
  const rig = idle();
  const count = rig.calls("list").length;
  const live = { mailbox_id: "m1", copy: copy(1, { log_id: "l2" }) };
  rig.event({ kind: "live", own: false, live }).run();
  expect(rig.calls("list")).toHaveLength(count);
  rig.event({ kind: "live", own: true, live }).run();
  expect(rig.calls("list")).toHaveLength(count + 1);
});

test("rule 2: a live copy that cannot be read counts as dropped, and names its mailbox and its number if it is the own one", () => {
  const rig = comes(idle(), copy(1));
  rig.event(unreadable("m2", 1n, false)).run();
  expect(status(rig.state).dropped).toBe(1);
  expect(heartbeatMail(rig.state)).toEqual({ mailbox_id: "m1", at_host: new Map([[session, 1n]]) });
  rig.event(unreadable("m1", 2n)).run();
  expect(status(rig.state).dropped).toBe(2);
  expect(rig.last("mail").request).toMatchObject({ request: { mailbox_id: "m1", reach: 2n } });
  expect(heartbeatMail(rig.state)).toEqual({ mailbox_id: "m1", at_host: new Map([[session, 1n]]) });
  rig.event(unreadable("m2", 1n)).run();
  expect(heartbeatMail(rig.state)).toEqual({});
});

test("rule 4: a heartbeat of a former connection or after the end changes nothing and names no next beat", () => {
  const former = idle();
  const fence = heartbeatFence(former.state, former.now);
  reconnect(former).answer("mail", page());
  ack(former);
  const ended = idle();
  const own = heartbeatFence(ended.state, ended.now);
  ended.event({ kind: "end", withinMs: 5_000 }).run();
  for (const [rig, old] of [
    [former, fence],
    [ended, own],
  ] as const) {
    unchanged(rig, { kind: "heartbeat", fence: old, mail: { ...known(9n), mailbox_id: "m2" } });
    unchanged(rig, {
      kind: "heartbeat",
      fence: old,
      mail: { state: "unknown", retry_after_ms: 3_000 },
      regular: true,
    });
  }
});

test("HB8: status names why each read went, what the host has had longest, and what is handled above the place", () => {
  const rig = comes(idle().advance(1_000), copy(1));
  expect(status(rig.state)).toMatchObject({ oldestOpen: 1_000, handledAbove: 0 });
  comes(rig.advance(2_000), copy(2));
  comes(rig, copy(3)).word("m2", "handled").word("m3", "handled");
  expect(status(rig.state)).toMatchObject({ oldestOpen: 1_000, handledAbove: 2 });
  ack(ack(rig).word("m1", "handled"));
  ack(rig);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(3n);
  expect(status(rig.state)).toMatchObject({ oldestOpen: undefined, handledAbove: 0 });
  beat(rig, known(4n)).answer("mail", page([copy(4)], 4n, { more: true }));
  rig.answer("mail", page([copy(5)]));
  beat(rig, { ...known(5n), gaps: true }).answer("mail", page([], 5n));
  rig.event({ kind: "changes", changes: [{ id: "T", topic: "T", kind: "follow" }] }).run();
  rig.answer("list", { status: "no_list", last_write: null });
  saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { start: true, whole: true } });
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 9n } });
  expect(status(rig.state).reads).toEqual({
    "from-place": 1,
    reach: 1,
    page: 1,
    gaps: 1,
    recovery: 1,
  });
});

test("HB8: what is handled counts above the answered place alone, before the first answer and while a read is out", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(1), copy(2)]))
    .word("m2", "handled");
  expect(status(rig.state).handledAbove).toBe(1);
  ack(beat(rig.word("m1", "handled"), known(3n)));
  ack(rig);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(2n);
  expect(status(rig.state).handledAbove).toBe(0);
});

test("section 2: two states that differ in a map or in a set alone have two texts", () => {
  const { state } = comes(idle(), copy(1));
  const others = [
    { ...state, putAside: new Map([["m1", 1]]) },
    { ...state, unfit: new Set(["mail"] as const) },
  ];
  expect(new Set([state, ...others].map(textOf)).size).toBe(3);
});
