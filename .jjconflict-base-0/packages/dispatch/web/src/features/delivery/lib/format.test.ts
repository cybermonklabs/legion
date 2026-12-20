import { expect, test } from "bun:test";
import { formatDue, formatMinutes, formatRate, pct } from "./format";

test("formatMinutes formats measured durations and says n/a when missing", () => {
  expect(formatMinutes(5)).toBe("5.0m");
  expect(formatMinutes(45)).toBe("45m");
  expect(formatMinutes(210)).toBe("3.5h");
  expect(formatMinutes(null)).toBe("n/a");
});

test("formatRate: a whole percentage, n/a when nothing ended in success or failure", () => {
  expect(formatRate(0.8667)).toBe("87%");
  expect(formatRate(null)).toBe("n/a");
});

test("pct: a percentage to the given number of decimals", () => {
  expect(pct(0.0496, 2)).toBe("4.96%");
  expect(pct(0.3306)).toBe("33.1%");
});

test("formatDue: a YYYY-MM-DD day as month and day, anything else an error", () => {
  expect(formatDue("2026-10-01")).toBe("Oct 1");
  expect(formatDue("2026-12-25")).toBe("Dec 25");
  expect(() => formatDue("tomorrow")).toThrow("day tomorrow is not YYYY-MM-DD");
});
