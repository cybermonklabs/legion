import { expect, test } from "bun:test";
import { durationText } from "@legion/contracts/elapsed-text";
import { formatMinutes, formatRate, pct } from "./format";

test("formatMinutes formats measured durations and says n/a when missing", () => {
  expect(formatMinutes(5)).toBe("5.0m");
  expect(formatMinutes(45)).toBe("45m");
  expect(formatMinutes(210)).toBe("3.5h");
  expect(formatMinutes(null)).toBe("n/a");
});

// R3-C1: a toned figure takes decimals past its usual ones where they would print it on the other
// side of its target (`lib/target.ts`'s `judgeFigure`); each bucket keeps its unit.
test("formatMinutes writes extra decimals past each bucket's usual ones", () => {
  expect([4.62, 44.6, 59.6, 192, 3024, null].map((minutes) => formatMinutes(minutes, 1))).toEqual([
    "4.62m",
    "44.6m",
    "59.6m",
    "3.20h",
    "2.10d",
    "n/a",
  ]);
});

// The extra decimals copy `durationText`'s bucket limits; each side of each limit holds the copy
// to the rule, so a figure never changes unit when it takes its extra decimals.
test("formatMinutes with extra decimals writes the unit durationText writes at each bucket limit", () => {
  const limits = [9.99, 10, 59.9, 60, 1439.9, 1440];
  expect(limits.map((minutes) => formatMinutes(minutes, 1).slice(-1))).toEqual(
    limits.map((minutes) => durationText(minutes).slice(-1))
  );
});

test("formatRate: a whole percentage, n/a when nothing ended in success or failure", () => {
  expect(formatRate(0.8667)).toBe("87%");
  expect(formatRate(null)).toBe("n/a");
});

test("pct: a percentage to the given number of decimals", () => {
  expect(pct(0.0496, 2)).toBe("4.96%");
  expect(pct(0.3306)).toBe("33.1%");
});
