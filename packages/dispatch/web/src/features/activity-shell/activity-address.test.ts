import { expect, test } from "bun:test";

import { ACTIVITY_WINDOW_MS, activityWindowOf, recentWindow } from "./activity-address";

const READ_AT = Date.parse("2027-01-02T05:00:00Z");

test("the recent window is the last 7 days up to the read", () => {
  expect(recentWindow(READ_AT)).toEqual({
    from: new Date(READ_AT - ACTIVITY_WINDOW_MS).toISOString(),
    to: new Date(READ_AT).toISOString(),
  });
});

test("with no window in the address the page reads the recent window when it reads", () => {
  expect(activityWindowOf("", "")).toBeNull();
});

test("the window of the address is kept exactly", () => {
  expect(activityWindowOf("2026-12-30T00:00:00Z", "2027-01-01T12:00:00Z")).toEqual({
    from: "2026-12-30T00:00:00.000Z",
    to: "2027-01-01T12:00:00.000Z",
  });
});

test("a window longer than 7 days is cut to the 7 days before its end", () => {
  const window = activityWindowOf("2026-12-01T00:00:00Z", "2027-01-01T00:00:00Z");
  expect(window?.to).toBe("2027-01-01T00:00:00.000Z");
  expect(Date.parse(window?.to ?? "") - Date.parse(window?.from ?? "")).toBe(ACTIVITY_WINDOW_MS);
});

test("a window that is not a time, or ends before it starts, gives the recent window", () => {
  expect(activityWindowOf("yesterday", "2027-01-01T00:00:00Z")).toBeNull();
  expect(activityWindowOf("2027-01-01T00:00:00Z", "2026-12-01T00:00:00Z")).toBeNull();
});
