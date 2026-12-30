import { expect, test } from "bun:test";
// The pure helper, not the card: a file that loads React DOM before a DOM is registered leaves
// every later browser file of the process with a React DOM that finds no document.
import { rangeText } from "./present";

test("an issue range shows its UTC dates", () => {
  expect(rangeText({ from: "2026-12-26T23:00:00Z", to: "2026-12-28T03:00:00Z" })).toBe(
    "26 Dec 2026 – 28 Dec 2026"
  );
  expect(rangeText({ from: "2026-12-26T01:00:00Z", to: "2026-12-26T23:00:00Z" })).toBe(
    "26 Dec 2026"
  );
});
