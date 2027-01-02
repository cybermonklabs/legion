import { expect, test } from "bun:test";
import { idle, page, Rig, STORED, saveAll } from "../../test/native/session-bench";

const HALF_A_MINUTE = 30_000;

/** @internal When each further `list` goes until then, counted from now, to a quarter of a second. */
function listsUntil(rig: Rig, until: number): readonly number[] {
  const from = rig.now;
  let before = rig.calls("list").length;
  const at: number[] = [];
  while (rig.now < until) {
    rig.advance(rig.now + 250);
    const { length } = rig.calls("list");
    if (length > before) at.push(rig.now - from);
    before = length;
  }
  return at;
}

test("a list without an answer goes again after 10, 20 and then 30 seconds, and a new connection and an answer begin that anew", () => {
  const rig = new Rig().event({ kind: "up" }).run();
  expect(rig.calls("list")).toHaveLength(1);
  expect(listsUntil(rig, 95_000)).toEqual([10_000, 30_000, 60_000, 90_000]);
  const up = rig.now;
  rig.event({ kind: "down" }).event({ kind: "up" }).run();
  expect(listsUntil(rig, up + HALF_A_MINUTE)).toEqual([10_000, 30_000]);
  rig.answer("list", STORED).answer("mail", page());
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "a", topic: "A", kind: "follow" }] }).run();
  expect(listsUntil(rig, rig.now + HALF_A_MINUTE)).toEqual([10_000, 30_000]);
});

test("the end of a list goes again after a quarter of a second", () => {
  const rig = idle();
  rig.event({ kind: "end", withinMs: 2_000 }).run();
  expect(rig.last("list").request.request).toMatchObject({ end: true });
  expect(listsUntil(rig, rig.now + 1_000)).toEqual([250, 500, 750, 1_000]);
});
