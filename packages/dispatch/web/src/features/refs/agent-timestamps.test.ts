import { expect, test } from "bun:test";
import { readAgentTimestamps } from "./agent-timestamps";

test("explicit UTC prose retains its written text and gives the exact instant", () => {
  expect([...readAgentTimestamps("At 2026-03-08 06:30:00 UTC, resume.")]).toEqual([
    {
      start: 3,
      end: 26,
      literal: "2026-03-08 06:30:00 UTC",
      datetime: "2026-03-08T06:30:00Z",
    },
  ]);
});

test("file names, invalid calendar days and non-UTC values stay literal", () => {
  for (const prose of [
    "snapshot-2026-03-08T06:30:00Z.log",
    "At 2026-02-30T06:30:00Z, resume.",
    "At 2026-03-08 06:30:00, resume.",
    "At 2026-03-08T06:30:00-04:00, resume.",
  ]) {
    expect([...readAgentTimestamps(prose)]).toEqual([]);
  }
});
