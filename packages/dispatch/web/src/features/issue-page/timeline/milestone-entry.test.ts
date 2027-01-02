import { expect, test } from "bun:test";
import * as asks from "./milestone-asks";
import * as words from "./milestone-dates";
import * as entry from "./milestone-entry";
import * as sign from "./milestone-sign";
import * as standing from "./milestone-standing";
import * as arithmetic from "./timeline-arithmetic";
import * as rows from "./timeline-milestone-rows";

test("the entry another feature reads holds each name once, from its one home", () => {
  expect(Object.keys(entry).sort()).toEqual([
    "NeedsYouLink",
    "SignGlyph",
    "asksForReader",
    "countedRuns",
    "datePieces",
    "forecasts",
    "instant",
    "isChild",
    "milestoneItems",
    "pastDue",
    "signLook",
    "timelineTasks",
    "useMinute",
    "useReader",
    "waitedAsks",
    "wallClock",
  ]);
  const shown = new Map(Object.entries(entry));
  for (const home of [asks, sign, standing, arithmetic, rows, words]) {
    for (const [name, value] of Object.entries(home)) {
      if (shown.has(name)) expect(shown.get(name)).toBe(value);
    }
  }
});
