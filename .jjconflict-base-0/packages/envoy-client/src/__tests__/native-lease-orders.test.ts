import { expect, test } from "bun:test";
import {
  LEASE_EVENTS,
  type LeaseEvent,
  leaseOrder,
  searchLeaseOrders,
} from "../../test/native/lease-orders";
import { orders } from "../../test/native/lease-orders.json";
import * as lease from "../native/lease";

const DEPTH = Number(process.env.LEGION_TEST_LEASE_DEPTH ?? 4);

const isEvent = (event: string): event is LeaseEvent =>
  LEASE_EVENTS.some((known) => known === event);

for (const { name, events } of orders) {
  test(name, () => {
    expect(events.filter((event) => !isEvent(event))).toEqual([]);
    expect(leaseOrder(lease, events.filter(isEvent)).faults).toEqual([]);
  });
}

test(`no order of ${DEPTH} events after each start breaks a promise to the host or the service`, () => {
  const { states, found } = searchLeaseOrders(lease, DEPTH);
  expect(Object.fromEntries(found)).toEqual({});
  expect(states).toBeGreaterThan(10_000);
});
