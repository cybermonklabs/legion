import { expect, test } from "bun:test";
import type { SessionList } from "@legion/contracts/envoy-native";
import {
  answerTo,
  beat,
  comes,
  copy,
  idle,
  known,
  list,
  page,
  type Rig,
  STORED,
  saveAll,
  under,
} from "../../test/native/session-bench";

const off = (topic: string) => new Map([["no_right", [topic]]] as const);
const standing = (log_id: string, list_seq: bigint, rest: Partial<SessionList> = {}) => ({
  ...list,
  log_id,
  list_seq,
  ...rest,
});

function changed(rig: Rig, ...named: Parameters<typeof standing>): void {
  rig.answer("list", { status: "changed", context_id: "c", list: standing(...named) });
  saveAll(rig);
}

function stored(rig: Rig, ...named: Parameters<typeof standing>): void {
  rig.answer("list", { ...STORED, list: standing(...named) });
  saveAll(rig);
}

const follow = (rig: Rig, topic: string): Rig =>
  rig.event({ kind: "changes", changes: [{ id: topic, topic, kind: "follow" }] }).run();

const tooLarge = (rig: Rig): Rig =>
  answerTo(rig, rig.last("list"), { refusal: { code: "list_too_large" } });

const signIn = { request: { start: true, add: [] } };
const addOfT = { request: { start: false, add: ["T"] } };

test("rule 11: a change that hears changed for another log goes again at once after the sign-in for that log, one time", () => {
  const rig = follow(idle(), "T");
  changed(rig, "l2", 5n);
  expect(rig.last("list").request).toMatchObject(signIn);
  stored(rig, "l2", 6n);
  expect(rig.last("list").request).toMatchObject(addOfT);
  const lists = rig.calls("list").length;
  changed(rig, "l3", 5n);
  expect(rig.calls("list")).toHaveLength(lists);
  rig.advance(rig.now + 5_000);
  expect(rig.last("list").request).toMatchObject(signIn);
});

test("rule 11: a sign-in under new rights begins a row of its own", () => {
  const rig = beat(idle(), { ...known(), taken_off: off("T") });
  saveAll(rig);
  changed(rig, "l1", 2n, { taken_off: off("T") });
  stored(rig, "l1", 3n, { taken_off: off("U") });
  const lists = rig.calls("list").length;
  expect(rig.last("list").request).toMatchObject({ request: { saved: ["T"] } });
  rig
    .event({ kind: "down" })
    .event({ kind: "rights", under: { ...under, context_id: "d" } })
    .event({ kind: "up", under: { ...under, context_id: "d" } })
    .run();
  expect(rig.calls("list")).toHaveLength(lists + 1);
  const still = standing("l1", 7n, { taken_off: off("U") });
  rig.answer("list", { status: "changed", context_id: "d", list: still });
  saveAll(rig);
  expect(rig.calls("list")).toHaveLength(lists + 2);
  expect(rig.last("list").request).toMatchObject({ request: { saved: ["U"] } });
});

test("rule 11: a sign-in for the log that a heartbeat names goes at once in the pause of a row", () => {
  const rig = beat(idle(), { ...known(), taken_off: off("T") });
  saveAll(rig);
  changed(rig, "l2", 2n, { taken_off: off("T") });
  expect(rig.last("list").request).toMatchObject(signIn);
  stored(rig, "l2", 3n, { taken_off: off("U") });
  changed(rig, "l2", 4n, { taken_off: off("U") });
  const lists = rig.calls("list").length;
  rig.advance(rig.now + 1_000);
  expect(rig.calls("list")).toHaveLength(lists);
  beat(rig, { ...known(), log_id: "l3", list_seq: 1n });
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toMatchObject(signIn);
});

test("rule 7: the sign-in for the log that a heartbeat names goes again at once after its first changed, also where a list before has had that repeat", () => {
  const rig = follow(idle(), "T");
  changed(rig, "l1", 5n, { topics: ["V"] });
  expect(rig.last("list").request).toMatchObject(addOfT);
  stored(rig, "l1", 6n, { topics: ["T"] });
  beat(rig.advance(rig.now + 60_000), { ...known(), log_id: "l2", list_seq: 1n });
  const lists = rig.calls("list").length;
  expect(rig.last("list").request).toMatchObject(signIn);
  changed(rig, "l2", 1n, { topics: ["T"] });
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toMatchObject(signIn);
  changed(rig, "l2", 2n, { topics: ["T"] });
  expect(rig.advance(rig.now + 4_999).calls("list")).toHaveLength(lists + 1);
  expect(rig.advance(rig.now + 1).calls("list")).toHaveLength(lists + 2);
});

test("rule 11: a list that is too large and leaves nothing to send ends the row", () => {
  const rig = follow(idle(), "T");
  changed(rig, "l2", 5n);
  stored(rig, "l2", 6n);
  saveAll(tooLarge(rig));
  const lists = rig.calls("list").length;
  beat(rig, { ...known(), log_id: "l3", list_seq: 1n });
  expect(rig.calls("list")).toHaveLength(lists + 1);
  changed(rig, "l3", 2n);
  expect(rig.calls("list")).toHaveLength(lists + 2);
  expect(rig.last("list").request).toMatchObject(signIn);
});

test("LO19 and rule 10: late copies of a log that was left begin one sign-in, and a heartbeat that names it begins another", () => {
  const rig = idle();
  rig.answer("mail", page());
  const lists = rig.calls("list").length;
  comes(rig, copy(1, { log_id: "l0" }));
  expect(rig.calls("list")).toHaveLength(lists + 1);
  changed(rig, "l1", 2n);
  stored(rig, "l1", 3n);
  const settled = rig.calls("list").length;
  for (const seq of [2, 3]) comes(rig, copy(seq, { log_id: "l0" }));
  expect(rig.calls("list")).toHaveLength(settled);
  beat(rig.advance(60_000), { ...known(), log_id: "l0", list_seq: 1n });
  expect(rig.calls("list")).toHaveLength(settled + 1);
  expect(rig.last("list").request).toMatchObject(signIn);
});
