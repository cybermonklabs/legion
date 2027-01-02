import { expect, test } from "bun:test";
import { shortDay } from "./short-day";

const NOW = new Date(2027, 0, 20, 9);

test.each([
  ["this year", new Date(2027, 0, 1, 12).toISOString(), "1 Jan"],
  ["another year", new Date(2026, 11, 31, 12).toISOString(), "31 Dec 2026"],
  ["no date", "soon", ""],
])("a day of %s", (_, at, words) => {
  expect(shortDay(at, NOW)).toBe(words);
});
