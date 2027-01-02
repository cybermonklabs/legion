import { expect, test } from "bun:test";

import { ApiError } from "../../api/client";
import { readableData } from "./detail-read";

const HELD = { title: "Queue grading Jobs" };

test("a read refused for access keeps none of its older data", () => {
  for (const error of [
    new ApiError(403, { code: "FORBIDDEN", error: "forbidden" }),
    new ApiError(404, { code: "ISSUE_NOT_FOUND", error: "issue not found" }),
  ]) {
    expect(readableData({ data: HELD, error })).toBeUndefined();
  }
});

test("a read that failed for another reason, or did not fail, keeps its data", () => {
  expect(
    readableData({ data: HELD, error: new ApiError(500, { code: "INTERNAL", error: "boom" }) })
  ).toBe(HELD);
  expect(readableData({ data: HELD, error: null })).toBe(HELD);
});
