import { expect, test } from "bun:test";
import { LATER_STARTS, searchOrders } from "../../test/native/role-orders/search";
import { endTimes, hasEnded } from "../native/role";
import { RoleActor } from "../native/role-actor";

const DEPTH = Number(process.env.LEGION_TEST_ROLE_DEPTH ?? 2);

test(`no order of ${DEPTH} events after each later start breaks a promise to the host or the service`, () => {
  const { states, found } = searchOrders({ RoleActor, endTimes, hasEnded }, DEPTH, LATER_STARTS);
  expect(Object.fromEntries(found)).toEqual({});
  expect(states).toBeGreaterThan(5_000);
});
