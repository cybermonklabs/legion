import { expect, test } from "bun:test";

import { placeRows } from "./row-lists";

const seconds = { a: 12, b: 10, c: 6, d: 2, e: 2 };

test("each row goes to one shard, the longest first to the shard with the least time", () => {
  expect(placeRows(["d", "a", "e", "b", "c"], seconds, 2)).toEqual([1, 1, 1, 2, 2]);
});

test("the shards' own processes agree on the placement, whatever order they list the rows in", () => {
  const rows = ["d", "a", "e", "b", "c", "new", "newer"];
  const reversed = placeRows([...rows].reverse(), seconds, 3);
  expect(reversed.reverse()).toEqual(placeRows(rows, seconds, 3));
});

test("a row without a measured time counts as the median row", () => {
  expect(placeRows(["a", "b", "c", "new", "d"], seconds, 2)).toEqual([1, 2, 1, 2, 1]);
});

test("rows with no measured time at all spread over the shards", () => {
  expect(placeRows(["w", "x", "y", "z"], seconds, 2)).toEqual([1, 2, 1, 2]);
});
