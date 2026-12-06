import { expect, test } from "bun:test";

import { testTimeout } from "../test-timeout";
import { calendarDay, dayCrossing, nextDayStart, PAGE_CLOCK_LEAD_MS } from "../visual-day";

// The day arithmetic e2e/visual-seed.ts decides with: whether the span from a write's start to the
// end of the last row's page leaves one day of the zone the pages are drawn in, and if it does,
// the instant the seed waits for before it writes the corpus again. The zone the visual review
// draws in is UTC, and the same arithmetic is held in a zone that changes its clocks and in one
// whose offset is a half hour, where a day's edge is no UTC midnight.

const at = (iso: string): Date => new Date(iso);

/** A visual row's span past the write's end: its page clock starts `PAGE_CLOCK_LEAD_MS` after
 *  `seededAt` and the row ends within its test timeout (e2e/test-timeout.ts). */
const drawnPastSeedMs = PAGE_CLOCK_LEAD_MS + testTimeout;

test("the calendar day of an instant is the day its zone's clock reads", () => {
  // The time of day the seed ended at in the merge-group run whose rows were drawn under
  // "Yesterday" (run 46773944057, 2026-12-01).
  const seededAt = at("2026-12-06T23:59:37Z");
  expect(calendarDay(seededAt, "UTC")).toBe("2026-12-06");
  expect(calendarDay(seededAt, "America/New_York")).toBe("2026-12-06");
  expect(calendarDay(seededAt, "Asia/Kolkata")).toBe("2026-12-07");
  // Midnight itself is the first instant of its day, not the last of the one before.
  expect(calendarDay(at("2026-12-07T00:00:00.000Z"), "UTC")).toBe("2026-12-07");
  expect(calendarDay(at("2026-12-06T23:59:59.999Z"), "UTC")).toBe("2026-12-06");
});

test("a window inside one UTC day does not cross", () => {
  const start = at("2026-12-06T12:00:00Z");
  const end = at("2026-12-06T12:00:09Z");
  expect(dayCrossing(start, new Date(end.getTime() + drawnPastSeedMs), "UTC")).toBeUndefined();
  // The last millisecond of the day is still the day.
  expect(dayCrossing(start, at("2026-12-06T23:59:59.999Z"), "UTC")).toBeUndefined();
});

test("a window that ends past UTC midnight crosses, and the next day starts at that midnight", () => {
  // The failed run's shape: the seed began before midnight and ended at 23:59:37Z, so its rows'
  // pages, whose clocks start at 00:00:37Z, read the next day.
  const start = at("2026-12-06T23:59:30Z");
  const end = at("2026-12-06T23:59:37Z");
  const midnight = at("2026-12-07T00:00:00.000Z");
  expect(dayCrossing(start, new Date(end.getTime() + drawnPastSeedMs), "UTC")).toEqual(midnight);
  // A window that ends on midnight itself has reached the next day.
  expect(dayCrossing(start, midnight, "UTC")).toEqual(midnight);
  expect(nextDayStart(start, "UTC")).toEqual(midnight);
  // An instant on midnight belongs to its own day, whose end is the next midnight.
  expect(nextDayStart(midnight, "UTC")).toEqual(at("2026-12-08T00:00:00.000Z"));
});

test("in a zone that changes its clocks, a day's edge is its own midnight on the change days", () => {
  const zone = "America/New_York";
  // 2026-03-08 springs forward at 02:00 EST to 03:00 EDT, so that day runs 23 hours.
  expect(nextDayStart(at("2026-03-08T05:00:00Z"), zone)).toEqual(at("2026-03-09T04:00:00Z"));
  // A window across the change itself, 01:58 EST to 03:02 EDT, stays on the one day although
  // the zone's clock jumped an hour inside it.
  expect(dayCrossing(at("2026-03-08T06:58:00Z"), at("2026-03-08T07:02:00Z"), zone)).toBeUndefined();
  // A window from 23:58 EDT to 00:02 EDT crosses at that night's midnight, 04:00Z.
  expect(dayCrossing(at("2026-03-09T03:58:00Z"), at("2026-03-09T04:02:00Z"), zone)).toEqual(
    at("2026-03-09T04:00:00Z")
  );
  // The same window in UTC crosses nothing: the edge is the zone's, not UTC's.
  expect(
    dayCrossing(at("2026-03-09T03:58:00Z"), at("2026-03-09T04:02:00Z"), "UTC")
  ).toBeUndefined();
  // 2026-11-01 falls back at 02:00 EDT to 01:00 EST, so that day runs 25 hours: from 00:30 EDT
  // its next day starts 24.5 hours later, at midnight EST.
  expect(nextDayStart(at("2026-11-01T04:30:00Z"), zone)).toEqual(at("2026-11-02T05:00:00Z"));
  expect(dayCrossing(at("2026-11-02T04:58:00Z"), at("2026-11-02T05:02:00Z"), zone)).toEqual(
    at("2026-11-02T05:00:00Z")
  );
});

test("in a half-hour zone, a day's edge is its midnight and UTC midnight is none", () => {
  const zone = "Asia/Kolkata";
  // UTC midnight is 05:30 IST, inside one Kolkata day.
  expect(dayCrossing(at("2026-12-06T23:59:00Z"), at("2026-12-07T00:01:00Z"), zone)).toBeUndefined();
  // Kolkata's midnight is 18:30Z.
  expect(dayCrossing(at("2026-12-06T18:29:00Z"), at("2026-12-06T18:31:00Z"), zone)).toEqual(
    at("2026-12-06T18:30:00Z")
  );
  expect(nextDayStart(at("2026-12-06T12:00:00Z"), zone)).toEqual(at("2026-12-06T18:30:00Z"));
});

test("a name that is no IANA zone is refused rather than read as UTC", () => {
  expect(() => calendarDay(at("2026-12-06T12:00:00Z"), "Mars/Olympus_Mons")).toThrow(RangeError);
});
