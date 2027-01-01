import { expect, test } from "bun:test";

import { DISPATCH_WRITING_BOXES } from "./dispatch-writing-box-reach";
import { DISPATCH_WRITINGS } from "./dispatch-writing-boxes";

test("each write of a box that a page can draw has one row that says where a reader reaches it", () => {
  const named = (rows: typeof DISPATCH_WRITINGS) =>
    rows.map(({ box, write }) => `${box} writing ${write}`).sort();
  expect(DISPATCH_WRITINGS.length).toBeGreaterThan(0);
  expect(named(DISPATCH_WRITING_BOXES)).toEqual(named(DISPATCH_WRITINGS));
});
