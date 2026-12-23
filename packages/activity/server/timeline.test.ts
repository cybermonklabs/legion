import { expect, test } from "bun:test";
import { observedSpans } from "./timeline";

test("clips tool intervals, merges overlaps within a phase, and never calls an unobserved gap a wait", () => {
  expect(
    observedSpans(
      [
        [5, 20, "tool"],
        [18, 32, "tool"],
        [90, 130, "waiting"],
        [50, 50, "model"],
        [130, 150, "tool"],
      ],
      10,
      100
    )
  ).toEqual([
    [10, 32, "tool"],
    [50, 50, "model"],
    [90, 100, "waiting"],
  ]);
});
