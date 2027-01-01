import { expect, test } from "bun:test";
import {
  LATE_STARTS,
  LATER_STARTS,
  SLOW_STARTS,
  searchOrders,
} from "../../test/native/role-orders/search";
import { endTimes, hasEnded } from "../native/role";
import { RoleActor } from "../native/role-actor";

const DEPTH = Number(process.env.LEGION_TEST_ROLE_DEPTH ?? 2);

for (const [what, starts, atLeast] of [
  ["later start", LATER_STARTS, 5_000],
  ["start with a late answer or an old lease", LATE_STARTS, 2_000],
  ["start after the 12 minutes of looks", SLOW_STARTS, 2_000],
] as const) {
  test(`no order of ${DEPTH} events after each ${what} breaks a promise to the host or the service`, () => {
    const { states, found } = searchOrders({ RoleActor, endTimes, hasEnded }, DEPTH, starts);
    expect(Object.fromEntries(found)).toEqual({});
    expect(states).toBeGreaterThan(atLeast);
  });
}
