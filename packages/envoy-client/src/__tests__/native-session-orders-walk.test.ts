import { expect, test } from "bun:test";
import { walkOrders } from "../../test/native/session-orders/walk";

for (const seed of [0, 1, 2]) {
  test(`session walk ${seed}: every reached state keeps the mail promises`, () => {
    const result = walkOrders(seed, 12);
    expect(result.order.length).toBeGreaterThan(0);
    expect(result.order.length).toBeLessThanOrEqual(12);
    expect(result.faults).toEqual([]);
  });
}

test("a walk with no steps still checks its start and its way out", () => {
  const result = walkOrders(0, 0);
  expect(result.order).toEqual([]);
  expect(result.faults).toEqual([]);
});
