import { expect, test } from "bun:test";

import { daysLeftLabel, expiryDateRange, expiryOf } from "./agent-token-expiry";

function inNewYork(run: () => void): void {
  const zone = process.env.TZ;
  process.env.TZ = "America/New_York";
  try {
    run();
  } finally {
    if (zone === undefined) delete process.env.TZ;
    else process.env.TZ = zone;
  }
}

test.each([
  ["the night the clocks go back", "2026-11-01T00:30:00-04:00", "2026-11-02", "2027-11-02"],
  ["the night before they go forward", "2027-03-13T23:30:00-05:00", "2027-03-14", "2028-03-13"],
  ["the night after summer time began", "2026-03-09T00:30:00-04:00", "2026-03-10", "2027-03-09"],
  ["the night before winter time begins", "2027-11-06T00:30:00-04:00", "2027-11-07", "2028-11-05"],
  ["the first minute of a day", "2026-12-30T00:00:30-05:00", "2026-12-31", "2027-12-30"],
  ["a plain day", "2026-12-30T12:00:00-05:00", "2026-12-31", "2027-12-31"],
])(
  "the dates offered for a new token run from tomorrow to the last day it can have, and each is sent as the day chosen: %s",
  (_when, at, min, max) => {
    inNewYork(() => {
      const now = Date.parse(at);
      expect(expiryDateRange(now)).toEqual({ max, min });
      const last = expiryOf("date", max, now);
      expect(last?.getTime()).toBeLessThan(now + 366 * 24 * 3_600_000);
      expect(expiryOf("date", min, now)?.getTime()).toBeGreaterThan(now);
      for (const chosen of [min, max]) {
        const sent = expiryOf("date", chosen, now);
        const day = [sent?.getFullYear(), (sent?.getMonth() ?? 0) + 1, sent?.getDate()];
        expect(day, `the day sent for ${chosen}`).toEqual(chosen.split("-").map(Number));
      }
    });
  }
);

test.each([
  [
    "ten minutes later, past midnight",
    "2026-12-30T23:50:00-05:00",
    "2026-12-31T00:00:30-05:00",
    "tomorrow",
  ],
  [
    "nearly a day later, the same date",
    "2026-12-30T00:10:00-05:00",
    "2026-12-30T23:50:00-05:00",
    "today",
  ],
  [
    "six dates on, an hour short of six days",
    "2027-03-12T12:00:00-05:00",
    "2027-03-18T12:00:00-04:00",
    "in 6 days",
  ],
  [
    "six dates on, over the spring change and past midnight",
    "2027-03-13T23:30:00-05:00",
    "2027-03-19T00:30:00-04:00",
    "in 6 days",
  ],
  [
    "six dates on, an hour over six days",
    "2026-10-30T12:00:00-04:00",
    "2026-11-05T12:00:00-05:00",
    "in 6 days",
  ],
])("the days left: %s", (_when, now, at, want) => {
  inNewYork(() => {
    expect(daysLeftLabel(new Date(at), Date.parse(now))).toBe(want);
  });
});
