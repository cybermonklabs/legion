import { expect, test } from "bun:test";
import { ageText, durationText } from "./elapsed-text";

const durations = [
  [0, "0.0m"],
  [5, "5.0m"],
  [9.5, "9.5m"],
  [59, "59m"],
  [59.6, "60m"],
  [120, "2.0h"],
  [179, "3.0h"],
  [210, "3.5h"],
  [1500, "1.0d"],
  [3024, "2.1d"],
  [13680, "9.5d"],
  [14400, "10d"],
  [20160, "14d"],
  [21000, "15d"],
] as const;

test.each(durations)("duration of %d minutes is %s", (minutes, expected) => {
  expect(durationText(minutes)).toBe(expected);
});

const MINUTE_MS = 60_000;
const HOUR_MS = 60 * MINUTE_MS;
const DAY_MS = 24 * HOUR_MS;

const ages = [
  ["0 s", 0, "just now", "just now", "0m", "0 s ago"],
  ["59 s", 59_000, "just now", "just now", "0m", "59 s ago"],
  ["90 min", 90 * MINUTE_MS, "1 hour ago", "1h ago", "1h", "1 h ago"],
  ["47 h", 47 * HOUR_MS, "2 days ago", "2d ago", "47h", "47 h ago"],
  ["49 h", 49 * HOUR_MS, "2 days ago", "2d ago", "2d", "2 d ago"],
  ["400 days", 400 * DAY_MS, "last year", "1y ago", "400d", "400 d ago"],
  ["-3 days", -3 * DAY_MS, "in 3 days", "in 3d", "0m", "0 s ago"],
] as const;

test.each(ages)("age of %s in all four styles", (_label, elapsed, long, narrow, short, seconds) => {
  expect(ageText(elapsed, "long", "en-US")).toBe(long);
  expect(ageText(elapsed, "narrow", "en-US")).toBe(narrow);
  expect(ageText(elapsed, "short", "en-US")).toBe(short);
  expect(ageText(elapsed, "seconds", "en-US")).toBe(seconds);
});
