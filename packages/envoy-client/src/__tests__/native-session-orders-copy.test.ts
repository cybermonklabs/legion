import { expect, test } from "bun:test";
import { EVENTS, play } from "../../test/native/session-orders/events";
import { startAt } from "../../test/native/session-orders/starts";
import { World } from "../../test/native/session-orders/world";

test("a world that branches off has all that the last event did to the service", () => {
  const from = startAt("just connected");
  for (const event of EVENTS) {
    const world = new World(from);
    if (!play(world, event)) continue;
    const branch = new World(world).own.plain;
    void world.own.live;
    expect([event, Bun.deepEquals(branch, world.own.plain)]).toEqual([event, true]);
  }
});
