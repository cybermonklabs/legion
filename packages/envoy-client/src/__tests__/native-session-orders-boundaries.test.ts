import { expect, test } from "bun:test";
import { boundaryFaults } from "../../test/native/session-orders/boundaries";

for (const boundary of ["own direct-address capabilities", "a named wait's one-day bound"]) {
  test(`session boundary: ${boundary}`, () => {
    expect(boundaryFaults(boundary)).toEqual([]);
  });
}

test("an event-order name does not become a finite boundary probe", () => {
  expect(boundaryFaults("a copy comes live")).toBeUndefined();
});
