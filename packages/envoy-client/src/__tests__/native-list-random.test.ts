import { expect, test } from "bun:test";
import { playOrder, searchLists } from "../../test/native/list-order-search";

test.each([
  { seed: 1, count: 120, steps: 40 },
  { seed: 10_000, count: 60, steps: 80 },
  { seed: 20_000, count: 30, steps: 160 },
])(
  "rules 6, 7, 9, 10 and 13: no debt of the list is lost or invented in $count orders of $steps events",
  (run) => {
    expect([...searchLists(run)]).toEqual([]);
  }
);

test("an answer before its request does not happen, and the order goes on without it", () => {
  expect(playOrder(["the list is answered", "the list is asked"])).toEqual({
    order: ["the list is asked"],
    faults: [],
  });
});
