import { expect, test } from "bun:test";

import { clickOnTestClock, requestWindowFloorMs } from "./event-feed-flush";

test("the request window takes a whole number of milliseconds above 0 and nothing else", () => {
  expect(requestWindowFloorMs(undefined)).toBe(2_500);
  expect(requestWindowFloorMs("400")).toBe(400);
  for (const value of [
    ...["", " ", "0", "-1", "2.5", "2_500", "2e3", "2500ms", "NaN", "Infinity"],
    ...["9".repeat(400), "9007199254740993"],
  ]) {
    expect(() => requestWindowFloorMs(value), value).toThrow("DISPATCH_E2E_REQUEST_WINDOW_MS");
  }
});

test("the request window opens at the click, however long after the watch it came", () => {
  const started = 10_000;
  const installedAt = 700;
  const inputAt = installedAt + 320;
  const clicked = clickOnTestClock(started, installedAt, inputAt);
  expect(clicked).toBe(10_320);
  const requestAt = started + (inputAt + 2_450 - installedAt);
  expect(requestAt - clicked).toBe(2_450);
  expect(requestAt - started).toBeGreaterThan(requestWindowFloorMs(undefined));
  expect(clickOnTestClock(started, installedAt, installedAt - 1)).toBe(started);
});
