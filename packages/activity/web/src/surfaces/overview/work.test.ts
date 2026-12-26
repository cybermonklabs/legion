import { expect, test } from "bun:test";
import { rangeText } from "./work";

test("an issue range shows its UTC dates", () => {
  expect(rangeText({ from: "2026-12-26T23:00:00Z", to: "2026-12-28T03:00:00Z" })).toBe(
    "26 Dec 2026 – 28 Dec 2026"
  );
  expect(rangeText({ from: "2026-12-26T01:00:00Z", to: "2026-12-26T23:00:00Z" })).toBe(
    "26 Dec 2026"
  );
});
