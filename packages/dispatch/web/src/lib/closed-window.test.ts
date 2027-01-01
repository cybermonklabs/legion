import { expect, test } from "bun:test";

import {
  holdsNoMoment,
  inWindow,
  rangeDays,
  rangeValue,
  readWindow,
  windowEnds,
} from "./closed-window";

const DAY = 86_400_000;
const NOW = Date.parse("2026-11-17T12:00:00Z");
const FIRST_TIME_THE_LIST_ROUTE_READS = Date.parse("0000-01-01T00:00:00Z");

test("<N>d is the last N times 24 hours up to now", () => {
  const week = readWindow("7d", NOW);
  expect(week).toEqual({ from: NOW - 7 * DAY, to: null });
  expect(inWindow(new Date(NOW - 7 * DAY).toISOString(), week)).toBe(true);
  expect(inWindow(new Date(NOW - 7 * DAY - 1).toISOString(), week)).toBe(false);
  expect(readWindow("0d", NOW)).toBeUndefined();
  expect(readWindow("1000000000d", NOW)).toBeUndefined();
});

test("<N>d that reaches back past the first time the list route reads is no window", () => {
  const furthest = Math.floor((NOW - FIRST_TIME_THE_LIST_ROUTE_READS) / DAY);
  expect(readWindow(`${furthest}d`, NOW)).toEqual({ from: NOW - furthest * DAY, to: null });
  expect(readWindow(`${furthest + 1}d`, NOW)).toBeUndefined();
});

test("<from>..<to> takes UTC dates or RFC 3339 times in Z, its start included, its end left out and either one open", () => {
  const week = readWindow("2026-11-03..2026-11-10", NOW);
  expect(week).toEqual({
    from: Date.parse("2026-11-03T00:00:00Z"),
    to: Date.parse("2026-11-10T00:00:00Z"),
  });
  expect(inWindow("2026-11-02T23:59:59Z", week)).toBe(false);
  expect(inWindow("2026-11-03T00:00:00Z", week)).toBe(true);
  expect(inWindow("2026-11-09T23:59:59Z", week)).toBe(true);
  expect(inWindow("2026-11-10T00:00:00Z", week)).toBe(false);
  expect(inWindow(null, week)).toBe(false);

  expect(readWindow("2026-11-03T10:30:00Z..2026-11-04T08:00:00.500Z", NOW)).toEqual({
    from: Date.parse("2026-11-03T10:30:00Z"),
    to: Date.parse("2026-11-04T08:00:00.500Z"),
  });
  expect(readWindow("2026-11-03..", NOW)).toEqual({
    from: Date.parse("2026-11-03T00:00:00Z"),
    to: null,
  });
  expect(readWindow("..2026-11-10", NOW)).toEqual({
    from: null,
    to: Date.parse("2026-11-10T00:00:00Z"),
  });
});

test("a value the grammar cannot read is no window, which holds every moment", () => {
  for (const value of [
    "..",
    "",
    "7",
    "yesterday",
    "2026-02-30..",
    "2026-11-03T10:30:00+01:00..",
    "2026-11-03T10:30:00..",
    "2026-11-03...2026-11-04",
  ]) {
    expect({ value, window: readWindow(value, NOW) }).toEqual({ value, window: undefined });
  }
  expect(inWindow(null, undefined)).toBe(true);
  expect(inWindow("2026-11-03T00:00:00Z", undefined)).toBe(true);
});

test("a range whose end is at or before its start holds no moment", () => {
  for (const [value, empty] of [
    ["2026-11-10..2026-11-03", true],
    ["2026-11-03..2026-11-03", true],
    ["2026-11-03T10:00:00Z..2026-11-03T10:00:00.001Z", false],
    ["2026-11-10..", false],
    ["..2026-11-03", false],
    ["7d", false],
  ] as const) {
    expect({ empty: holdsNoMoment(readWindow(value, NOW)), value }).toEqual({ empty, value });
  }
  expect(inWindow("2026-11-05T12:00:00Z", readWindow("2026-11-10..2026-11-03", NOW))).toBe(false);
});

test("the days a reader picks are both included: they write the day after the last one, and read back the same", () => {
  for (const [from, to, value] of [
    ["2026-11-03", "2026-11-09", "2026-11-03..2026-11-10"],
    ["2026-11-10", "2026-11-10", "2026-11-10..2026-11-11"],
    ["2026-11-03", "", "2026-11-03.."],
    ["", "2026-12-31", "..2027-01-01"],
  ] as const) {
    expect(rangeValue(from, to)).toBe(value);
    expect(rangeDays(value)).toEqual({ from, to });
  }
  expect(rangeDays("2026-11-03T10:30:00Z..2026-11-04T08:00:00Z")).toEqual({
    from: "2026-11-03",
    to: "2026-11-04",
  });
  expect(rangeValue("", "")).toBeUndefined();
  expect(rangeValue("2026-11-10", "2026-11-09")).toBeUndefined();
  expect(rangeDays("7d")).toBeUndefined();
});

test("the ends a list route is asked for are the window's own, each only where it has one", () => {
  expect(windowEnds(readWindow("2026-11-03..2026-11-10", NOW))).toEqual({
    from: "2026-11-03T00:00:00.000Z",
    to: "2026-11-10T00:00:00.000Z",
  });
  expect(windowEnds(readWindow("7d", NOW))).toEqual({
    from: "2026-11-10T12:00:00.000Z",
    to: undefined,
  });
  expect(windowEnds(undefined)).toEqual({ from: undefined, to: undefined });
});
