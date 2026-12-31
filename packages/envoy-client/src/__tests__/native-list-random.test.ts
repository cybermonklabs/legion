import { expect, test } from "bun:test";
import { BROKEN } from "../../test/native/list-order-broken";
import { REPAIRED_CALLS } from "../../test/native/list-order-calls-repaired";
import { KNOWN } from "../../test/native/list-order-known";
import { playOrder, searchLists } from "../../test/native/list-order-search";
import { TOLD } from "../../test/native/list-order-told";
import { REPAIRED_TOPICS } from "../../test/native/list-order-topics-repaired";

test.each([
  { seed: 61, count: 20, steps: 40 },
  { seed: 149, count: 20, steps: 40 },
  { seed: 10_000, count: 12, steps: 80 },
  { seed: 20_000, count: 4, steps: 160 },
])(
  "rules 6, 7, 9, 10 and 13: no debt of the list is lost or invented in $count orders of $steps events",
  (run) => {
    expect([...searchLists(run)]).toEqual([]);
  }
);

test.each([...KNOWN, ...REPAIRED_CALLS, ...REPAIRED_TOPICS, ...TOLD])(
  "rules 7, 9, 10, 11 and 13: $name",
  ({ order }) => {
    expect(playOrder(order)).toEqual({ order, faults: [] });
  }
);

test.each(BROKEN)("a library that $name is found: $statement", ({ order, Library, statement }) => {
  expect(playOrder(order, Library).faults).toContain(statement);
  expect(playOrder(order)).toEqual({ order, faults: [] });
});

test("an answer before its request does not happen, and the order goes on without it", () => {
  expect(playOrder(["the list is answered", "the list is asked"])).toEqual({
    order: ["the list is asked"],
    faults: [],
  });
});
