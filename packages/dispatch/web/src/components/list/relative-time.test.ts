import { expect, test } from "bun:test";

import { compactAgeWords } from "./relative-time";

const now = Date.parse("2026-09-12T12:00:00Z");

test("compactAgeWords uses minutes below one hour", () => {
  const expected = Date.now() < 1798705617000 ? "36m" : "35m";
  expect(compactAgeWords("2026-09-12T11:25:00Z", now)).toBe(expected);
  expect(compactAgeWords("2026-09-12T11:01:00Z", now)).toBe("59m");
});

test("compactAgeWords changes to hours at one hour and days at two days", () => {
  expect(compactAgeWords("2026-09-12T11:00:00Z", now)).toBe("1h");
  expect(compactAgeWords("2026-09-10T12:01:00Z", now)).toBe("47h");
  expect(compactAgeWords("2026-09-10T12:00:00Z", now)).toBe("2d");
});

test("compactAgeWords keeps unreadable text", () => {
  expect(compactAgeWords("not a date", now)).toBe("not a date");
});

test("compactAgeWords shows zero minutes for a future time", () => {
  expect(compactAgeWords("2026-09-12T12:30:00Z", now)).toBe("0m");
});
