import { expect, test } from "bun:test";
import { drawSteady, playSteady, searchSteady } from "../../test/native/role-orders/steady";
import { BROKEN_STEADY_CLIENTS } from "../../test/native/role-orders/steady-broken-clients";
import type { OrderLibrary } from "../../test/native/role-orders/world";
import { endTimes, hasEnded } from "../native/role";
import { RoleActor } from "../native/role-actor";

const [nth, of] = (process.env["LEGION_TEST_ROLE_STEADY_SHARE"] ?? "").split("/").map(Number);
const DRAWN = 100;

const library: OrderLibrary = { RoleActor, endTimes, hasEnded };

for (const [name, { breaks, steady, fault }] of Object.entries(BROKEN_STEADY_CLIENTS)) {
  test(`the count of calls finds a library that ${name}`, () => {
    expect(playSteady(library, steady).faults).toEqual([]);
    expect(playSteady(breaks(library), steady).faults).toContain(fault);
  });
}

test("no kind of call goes on faster than its longest pause, whichever answers it gets for ten minutes", () => {
  const isWhole = nth !== undefined && of !== undefined;
  const { plays, found } = isWhole
    ? searchSteady(library, { nth, of })
    : drawSteady(library, DRAWN, 1);
  expect(Object.fromEntries(found)).toEqual({});
  expect(plays).toBeGreaterThanOrEqual(DRAWN);
});
