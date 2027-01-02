import { expect, test } from "bun:test";
import { BOUNDARIES, boundaryFaults } from "../../test/native/session-orders/boundaries";

for (const boundary of BOUNDARIES) {
  test(`session boundary: ${boundary}`, () => {
    expect(boundaryFaults(boundary)).toEqual([]);
  });
}
