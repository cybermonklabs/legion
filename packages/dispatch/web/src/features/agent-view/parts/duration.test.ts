import { expect, test } from "bun:test";
import { formatDuration } from "./duration";

test("a span prints in the one unit its size falls in, at each unit's edges", () => {
  expect(
    [
      -5, 0, 999, 1000, 1049, 1050, 59_949, 59_950, 59_999, 60_000, 125_000, 3_599_999, 3_600_000,
      3_840_000,
    ].map(formatDuration)
  ).toEqual([
    "0ms",
    "0ms",
    "999ms",
    "1s",
    "1s",
    "1.1s",
    "59.9s",
    "59.9s",
    "59.9s",
    "1m 00s",
    "2m 05s",
    "59m 59s",
    "1h 00m",
    "1h 04m",
  ]);
});
