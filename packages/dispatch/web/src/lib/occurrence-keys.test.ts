import { expect, test } from "bun:test";

import { occurrenceKeys } from "./occurrence-keys";

test("an item's key is its identity and its count among the earlier items of that identity", () => {
  const keys = occurrenceKeys(["a", "b", "a", "a#1", "a"], (item) => item);

  expect(new Set(keys).size).toBe(5);
  expect(keys).toEqual(occurrenceKeys(["a", "b", "a", "a#1", "a"], (item) => item));
});

test("an item keeps its key when items of other identities move around it", () => {
  const before = occurrenceKeys(["x", "y", "z"], (item) => item);
  const after = occurrenceKeys(["z", "x", "y"], (item) => item);

  expect(after).toEqual([before[2], before[0], before[1]]);
});

test("two items of one identity keep their order's keys when an item of another identity is added", () => {
  const before = occurrenceKeys(["run", "run"], (item) => item);
  const after = occurrenceKeys(["new", "run", "run"], (item) => item);

  expect(after.slice(1)).toEqual(before);
});
