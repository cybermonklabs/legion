import { expect, test } from "bun:test";
import { formatMinutes } from "./format";

test("formatMinutes formats measured durations and says n/a when missing", () => {
  expect(formatMinutes(5)).toBe("5.0m");
  expect(formatMinutes(45)).toBe("45m");
  expect(formatMinutes(210)).toBe("3.5h");
  expect(formatMinutes(null)).toBe("n/a");
});
