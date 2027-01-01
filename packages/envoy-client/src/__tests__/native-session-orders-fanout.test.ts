import { expect, test } from "bun:test";
import { SESSION } from "../../test/native/session-judge/context";
import { play } from "../../test/native/session-orders/events";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";
import { changes } from "../../test/native/session-orders/host-side";
import { observesLists } from "../../test/native/session-orders/list-stores";
import { startAt } from "../../test/native/session-orders/starts";
import { hasList, restores } from "../../test/native/session-orders/stored";
import { NEXT_TOPIC } from "../../test/native/session-orders/topic-events";
import { World } from "../../test/native/session-orders/world";

test("a list that fan-out still holds permits copies after both list stores lose it", () => {
  const world = startAt("idle");
  const empty = new World().service.moment();
  world.service.holdFanout(true);
  world.service.restore({ log: empty.log, records: empty.records });
  expect(hasList(world)).toBe(true);
  expect(world.service.moment().fanout.rows.get(SESSION)?.list.topics).not.toEqual([]);
});

test("fan-out holding and reading preserve queued messages and frame association", () => {
  const world = startAt("idle");
  const before = world.last;
  expect(play(world, "fan-out stops reading")).toBe(true);
  expect(play(world, "a copy is stored, and its live copy is lost")).toBe(true);
  expect(world.last).toBe(before);
  expect(play(world, "fan-out reads")).toBe(true);
  expect(world.last).toBe(before + 1n);
  expect(world.copies.at(-1)?.seq).toBe(before + 1n);
  expect(world.own.frames).toBe(world.ways.length);
  expect(world.judge.faults).toEqual([]);
});

test("a held fan-out row and the unread list remain distinct in the search key", () => {
  const world = startAt("idle");
  world.service.holdFanout(true);
  changes(world, NEXT_TOPIC);
  expect(play(world, "list is answered")).toBe(true);
  const held = new World(world);
  expect(held.service.moment().fanout.place.log_seq).toBeLessThan(held.service.moment().log.last);
  expect(play(world, "fan-out reads")).toBe(true);
  expect(held.key()).not.toBe(world.key());
});

test("an unread renewal remains in the key by its own log number", () => {
  const left = startAt("idle");
  left.service.holdFanout(true);
  const { log } = left.service.moment();
  const old = log.lists.get(SESSION);
  if (old === undefined) throw new Error("no list to renew");
  const entry = {
    ...old,
    log_seq: log.last + 1n,
    write_id: "a".repeat(32),
    count: old.count + 1n,
  };
  const renewed = { ...log, last: entry.log_seq, lists: new Map(log.lists).set(SESSION, entry) };
  left.service.restore({
    log: {
      ...renewed,
      entries: [
        ...log.entries,
        { kind: "list", session: SESSION, entry, storedAt: left.service.clock.now() },
      ],
    },
  });
  const right = new World(left);
  right.service.restore({ log: { ...renewed, entries: log.entries } });
  expect(left.key()).not.toBe(right.key());
  expect(play(left, "fan-out reads")).toBe(true);
  expect(play(right, "fan-out reads")).toBe(true);
  expect(left.service.moment().fanout.rows.get(SESSION)?.write_id).toBe(entry.write_id);
  expect(right.service.moment().fanout.rows.get(SESSION)?.write_id).toBe(old.write_id);
});

const LOST = "follows: a heartbeat-confirmed list was lost, and the host saved no gap";

function confirmedThenLost(): World {
  const world = startAt("idle");
  expect(play(world, "heartbeat is answered")).toBe(true);
  expect(world.service.moment().fanout.rows.get(SESSION)?.list.list_seq).toBe(3n);
  restores(world, "the newest list in both");
  return world;
}

test("a confirmed list lost in both stores stays lost although two later lists are stored", () => {
  const world = confirmedThenLost();
  expect(play(world, "another program has stored a list")).toBe(true);
  expect(play(world, "another program has stored a list")).toBe(true);
  expect(play(world, "heartbeat is answered")).toBe(true);
  expect(world.judge.mailMissing(world, 0)).toContain(LOST);
});

test("a program that starts anew does not end what its host is owed for a lost list", () => {
  const world = confirmedThenLost();
  expect(play(world, "the program starts anew")).toBe(true);
  expect(world.judge.mailMissing(world, 0)).toContain(LOST);
});

test("a list that one store still holds is not lost", () => {
  const world = startAt("idle");
  expect(play(world, "heartbeat is answered")).toBe(true);
  restores(world, "the log");
  expect(play(world, "heartbeat is answered")).toBe(true);
  expect(world.judge.mailMissing(world, 0)).not.toContain(LOST);
});

for (const order of [
  "heartbeat is answered → the newest list in both are restored → the session moves on its path",
  "heartbeat is answered by another copy of the service → the newest list in both are restored → the session moves on its path",
  "heartbeat is answered by another copy of the service → the session moves on its path → the newest list in both are restored",
])
  test(`a list lost beside a move brings no gap that the service does not hold: ${order}`, () => {
    expect(faultsOfOrder("a marked whole-list retry", `${order} → all is healed`)).toEqual([]);
  });

test("a gap that the service notes before a move is still owed after it", () => {
  const world = confirmedThenLost();
  expect(play(world, "heartbeat is answered")).toBe(true);
  expect(play(world, "the session moves on its path")).toBe(true);
  expect(world.judge.mailMissing(world, 0)).toContain(LOST);
});

const ENDS = "the old stay ends, and the session moves on its path";
const READ = "heartbeat is answered → the newest list in both are restored";
const UNREAD =
  "fan-out stops reading → the host changes a topic → list is answered → the newest list in both are restored";

test("the end of the old stay notes a lost list that fan-out has read, and that gap is owed after the move", () => {
  const world = confirmedThenLost();
  expect(world.service.gaps(SESSION)).toEqual([]);
  expect(play(world, ENDS)).toBe(true);
  expect(world.service.gaps(SESSION)).toHaveLength(1);
  expect(world.judge.mailMissing(world, 0)).toContain(LOST);
});

test("the end of the old stay notes no lost list that fan-out has not read, and none is owed", () => {
  const world = startAt("idle");
  expect(play(world, "heartbeat is answered")).toBe(true);
  expect(play(world, "fan-out stops reading")).toBe(true);
  const { log, records } = world.service.moment();
  expect(play(world, "the host changes a topic")).toBe(true);
  expect(play(world, "list is answered")).toBe(true);
  world.service.restore({ log, records });
  observesLists(world);
  expect(play(world, ENDS)).toBe(true);
  expect(world.service.gaps(SESSION)).toEqual([]);
  expect(world.judge.mailMissing(world, 0)).not.toContain(LOST);
});

for (const order of [READ, UNREAD])
  test(`the host hears of what the end of the old stay has noted, and of nothing else: ${order}`, () => {
    expect(faultsOfOrder("idle", `${order} → ${ENDS} → all is healed`)).toEqual([]);
  });

test("a gap that the service has not noted before a move is owed no more", () => {
  const world = confirmedThenLost();
  expect(play(world, "the session moves on its path")).toBe(true);
  expect(world.judge.mailMissing(world, 0)).not.toContain(LOST);
});

test("the first list after a move brings its gap where both stores have lost one of that stay under another log", () => {
  const order = `${ENDS} → another program has stored a list → heartbeat is answered → the log and the records are restored`;
  expect(faultsOfOrder("a marked whole-list retry", `${order} → all is healed`)).toEqual([]);
});
