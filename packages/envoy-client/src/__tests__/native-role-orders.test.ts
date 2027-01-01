import { expect, test } from "bun:test";
import {
  BROKEN_CLIENTS,
  broken,
  RIGHT_AS_WELL,
} from "../../test/native/role-orders/broken-clients";
import { endings, orders } from "../../test/native/role-orders/orders.json";
import {
  EARLY_STARTS,
  playOrder,
  SLOW_STARTS,
  searchOrders,
} from "../../test/native/role-orders/search";
import { EVENTS, type OrderEvent, type OrderLibrary } from "../../test/native/role-orders/world";
import { endTimes, hasEnded } from "../native/role";
import { RoleActor } from "../native/role-actor";

const DEPTH = Number(process.env["LEGION_TEST_ROLE_DEPTH"] ?? 2);

const library: OrderLibrary = { RoleActor, endTimes, hasEnded };

const isEvent = (event: string): event is OrderEvent => EVENTS.some((known) => known === event);

for (const { name, events } of orders) {
  test(name, () => {
    expect(events.filter((event) => !isEvent(event))).toEqual([]);
    expect(playOrder(library, events.filter(isEvent))).toEqual([]);
  });
}

for (const [name, { breaks, order, fault }] of Object.entries(BROKEN_CLIENTS)) {
  test(`the judge finds a library that ${name}`, () => {
    expect(playOrder(library, order)).toEqual([]);
    expect(playOrder(broken(library, breaks), order)).toContain(fault);
  });
}

for (const [name, { breaks, order }] of Object.entries(RIGHT_AS_WELL)) {
  test(`the judge takes a library for right that ${name}`, () => {
    expect(playOrder(broken(library, breaks), order)).toEqual([]);
  });
}

for (const { name, events } of endings) {
  test(`E5: ${name}, with 1 second, 5 seconds and a minute for the end`, () => {
    for (const withinMs of [1_000, 5_000, 60_000]) {
      const bounded = { ...library, endsWithinMs: withinMs };
      expect(events.filter((event) => !isEvent(event))).toEqual([]);
      expect(playOrder(bounded, events.filter(isEvent))).toEqual([]);
    }
  });
}

for (const [what, starts, atLeast] of [
  ["early start", EARLY_STARTS, 5_000],
  ["start after the 12 minutes of looks", SLOW_STARTS, 2_000],
] as const) {
  test(`no order of ${DEPTH} events after each ${what} breaks a promise to the host or the service`, () => {
    const { states, found } = searchOrders(library, DEPTH, starts);
    expect(Object.fromEntries(found)).toEqual({});
    expect(states).toBeGreaterThan(atLeast);
  });
}
