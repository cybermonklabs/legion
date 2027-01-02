import { expect, test } from "bun:test";

import { ApiError } from "../../api/client";
import type { DetailScope } from "./detail-address";
import { emptyWindow, issuePullsQuery, readableData } from "./detail-read";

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

const PINNED: DetailScope = {
  cut: "",
  from: "2027-01-01T07:00:00.000Z",
  pinned: true,
  project: "INFRA",
  to: "2027-01-02T07:00:00.000Z",
};

test("a pinned window is empty when its time is at or before its start, live windows never", () => {
  expect(emptyWindow(PINNED)).toBe(false);
  expect(emptyWindow({ ...PINNED, cut: "2027-01-01T07:00:00.000Z" })).toBe(true);
  expect(emptyWindow({ ...PINNED, cut: "2027-01-01T06:59:59.999999Z" })).toBe(true);
  expect(emptyWindow({ ...PINNED, cut: "2027-01-01T07:00:00.000001Z" })).toBe(false);
  expect(emptyWindow({ ...PINNED, from: "2027-01-03T00:00:00.000Z" })).toBe(true);
  expect(emptyWindow({ ...PINNED, from: "2027-01-03T00:00:00.000Z", pinned: false })).toBe(false);
});

test("the live pull request list is read again every minute", () => {
  expect(issuePullsQuery("INFRA-9412").refetchInterval).toBe(60_000);
});
