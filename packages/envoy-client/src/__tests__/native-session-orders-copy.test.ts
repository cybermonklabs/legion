import { expect, test } from "bun:test";
import { EVENTS, play } from "../../test/native/session-orders/events";
import { STARTS, startAt } from "../../test/native/session-orders/starts";
import { World } from "../../test/native/session-orders/world";

test("a world that branches off has all that the last event did to the service, whichever event it was", () => {
  const left = new Set(EVENTS);
  for (const start of STARTS) {
    if (left.size === 0) break;
    const from = startAt(start);
    for (const event of left) {
      const world = new World(from);
      if (!play(world, event)) continue;
      const branch = new World(world).own.plain;
      void world.own.live;
      expect([event, Bun.deepEquals(branch, world.own.plain)]).toEqual([event, true]);
      left.delete(event);
    }
  }
  expect([...left]).toEqual([]);
});
