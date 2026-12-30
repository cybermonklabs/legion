import { expect, test } from "bun:test";

import { expiryDateRange, expiryOf } from "./agent-token-expiry";

test.each([
  ["the night the clocks go back", "2026-11-01T00:30:00-04:00", "2026-11-02", "2027-11-02"],
  ["the night before they go forward", "2027-03-13T23:30:00-05:00", "2027-03-14", "2028-03-13"],
  ["a plain day", "2026-12-30T12:00:00-05:00", "2026-12-31", "2027-12-31"],
])(
  "the dates offered for a new token run from tomorrow to the 366th day by the calendar: %s",
  (_when, at, min, max) => {
    const zone = process.env.TZ;
    process.env.TZ = "America/New_York";
    try {
      const now = Date.parse(at);
      expect(expiryDateRange(now)).toEqual({ max, min });
      const last = expiryOf("date", max, now);
      expect(last?.getTime()).toBeLessThan(now + 366 * 24 * 3_600_000);
      expect(expiryOf("date", min, now)?.getTime()).toBeGreaterThan(now);
    } finally {
      if (zone === undefined) delete process.env.TZ;
      else process.env.TZ = zone;
    }
  }
);
