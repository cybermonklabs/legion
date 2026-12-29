import { expect, test } from "bun:test";
import { endings, orders } from "../../test/native/role-orders/orders.json";
import { playOrder, searchOrders } from "../../test/native/role-orders/search";
import { EVENTS, type OrderEvent, type OrderLibrary } from "../../test/native/role-orders/world";
import { isDone } from "../native/lease";
import { isSettled } from "../native/role";
import { RoleActor } from "../native/role-actor";
import { sharesOf } from "../native/role-mail";

const DEPTH = Number(process.env.LEGION_TEST_ROLE_DEPTH ?? 2);

const library: OrderLibrary = {
  RoleActor,
  timesOf: sharesOf,
  hasEnded: (role, isLate) =>
    isDone(role.lease) && (isLate ? role.mail.endings.length === 0 : isSettled(role)),
};

const isEvent = (event: string): event is OrderEvent => EVENTS.some((known) => known === event);

for (const { name, events } of orders) {
  test(name, () => {
    expect(events.filter((event) => !isEvent(event))).toEqual([]);
    expect(playOrder(library, events.filter(isEvent))).toEqual([]);
  });
}

for (const { name, events } of endings) {
  test(`E5: ${name}, with 1 second, 5 seconds and a minute for the end`, () => {
    for (const withinMs of [1_000, 5_000, 60_000]) {
      const bounded = { ...library, timesOf: () => sharesOf(withinMs) };
      expect(events.filter((event) => !isEvent(event))).toEqual([]);
      expect(playOrder(bounded, events.filter(isEvent))).toEqual([]);
    }
  });
}

test(`no order of ${DEPTH} events after each start breaks a promise to the host or the service`, () => {
  const { states, found } = searchOrders(library, DEPTH);
  expect(Object.fromEntries(found)).toEqual({});
  expect(states).toBeGreaterThan(5_000);
});
