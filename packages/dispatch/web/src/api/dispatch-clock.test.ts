import { expect, spyOn, test } from "bun:test";

import { dispatchNow, noteDispatchTime } from "./dispatch-clock";

const HOUR_MS = 3_600_000;

test("a step of the system clock leaves Dispatch's time as the page reads it", () => {
  const dispatchAt = Date.parse("2030-01-01T00:00:00Z");
  const start = performance.now();
  noteDispatchTime(dispatchAt);
  const stepped = spyOn(Date, "now").mockReturnValue(Date.now() + HOUR_MS);
  try {
    const read = dispatchNow() ?? Number.NaN;
    expect(read - dispatchAt).toBeGreaterThan(-1);
    expect(read - dispatchAt).toBeLessThan(performance.now() - start + 1);
  } finally {
    stepped.mockRestore();
  }
});

test("a later answer that reads Dispatch's time as earlier leaves the page's reading of it", () => {
  const dispatchAt = Date.parse("2030-01-01T00:00:00Z");
  noteDispatchTime(dispatchAt);
  noteDispatchTime(dispatchAt - HOUR_MS);
  expect(dispatchNow() ?? Number.NaN).toBeGreaterThanOrEqual(dispatchAt);
  noteDispatchTime(dispatchAt + HOUR_MS);
  expect(dispatchNow() ?? Number.NaN).toBeGreaterThanOrEqual(dispatchAt + HOUR_MS);
});
