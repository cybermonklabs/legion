import { expect, test } from "bun:test";
import { PANE_DAY_LEAST, paneFirstScroll, paneTimeWidth } from "./GanttChart";
import { HOUR } from "./gantt-time";

const DAY = 24 * HOUR;

test("a pane's day is never narrower than its least, on a phone too, and the rest of the time scrolls in from the side", () => {
  // A phone's column of 243 px would show 30 days at 8 px a day: the day keeps its least.
  expect(paneTimeWidth(243, 60 * DAY, 30 * DAY)).toBe(60 * PANE_DAY_LEAST);
  // Four days across 380 px is 95 px a day, wider than the least, and stays so.
  expect(paneTimeWidth(380, 10 * DAY, 4 * DAY)).toBe(950);
  // An axis shorter than the column fills it.
  expect(paneTimeWidth(380, 2 * DAY, 4 * DAY)).toBe(380);
});

test("a pane's time first scrolls now a quarter in, or further left where a passed due day's words would start before the column", () => {
  expect(paneFirstScroll(1000, 240, undefined)).toBe(940);
  // The due day's words end at its line at 950 px and are 70 px wide: they start at 880.
  expect(paneFirstScroll(1000, 240, { at: 950, words: 70 })).toBe(880);
  // Words that fit with now a quarter in leave the place as it is.
  expect(paneFirstScroll(1000, 240, { at: 1020, words: 70 })).toBe(940);
  expect(paneFirstScroll(20, 240, undefined)).toBe(0);
});
