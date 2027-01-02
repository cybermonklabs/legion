import { expect, test } from "bun:test";
import { EVENTS, play } from "../../test/native/session-orders/events";
import { STARTS, startAt } from "../../test/native/session-orders/starts";
import { World } from "../../test/native/session-orders/world";

const SECOND = [
  ["idle", "the connection breaks", "a connection stands"],
  ["idle", "fan-out stops reading", "fan-out reads"],
  ["a sign-in beside all else", "receipt is answered late", "receipt gets its late answer"],
  [
    "a refusal beside a mailbox that came and went",
    "refuse is answered late",
    "refuse gets its late answer",
  ],
] as const;

const PARTS = 6;

for (let part = 0; part < PARTS; part += 1) {
  test(`a world that branches off has all that the last event did to the service, part ${part + 1} of ${PARTS} of the events`, () => {
    const left = new Set(EVENTS.filter((_, at) => at % PARTS === part));
    const playAll = (from: World) => {
      for (const event of left) {
        const world = new World(from);
        if (!play(world, event)) continue;
        const branch = new World(world).own.plain;
        void world.own.live;
        expect([event, Bun.deepEquals(branch, world.own.plain)]).toEqual([event, true]);
        left.delete(event);
      }
    };
    for (const [start, first, second] of SECOND) {
      if (!left.has(second)) continue;
      const from = new World(startAt(start));
      expect([first, play(from, first)]).toEqual([first, true]);
      playAll(from);
      expect([second, left.has(second)]).toEqual([second, false]);
    }
    for (const start of STARTS) {
      if (left.size === 0) break;
      playAll(startAt(start));
    }
    expect([...left]).toEqual([]);
  });
}
