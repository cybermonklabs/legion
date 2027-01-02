import { expect, test } from "bun:test";
import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";

import { HOUR, wallClock } from "../plan-filter/gantt-time";
import type { MilestoneForecast } from "./milestone-forecast";
import { forecasts } from "./timeline-arithmetic";
import { hoursFromNow, TIMELINE_NOW as NOW, timelineRun, timelineTask } from "./timeline-fixture";
import { milestoneItems, milestoneLateness } from "./timeline-milestone-rows";
import { milestonePieces } from "./timeline-milestones";

const UTC = wallClock("UTC");
const DAYS = {
  day: (at: number) => new Date(at).toISOString().slice(0, 10),
  now: NOW,
  sameDay: (one: number, other: number) =>
    new Date(one).toISOString().slice(0, 10) === new Date(other).toISOString().slice(0, 10),
};
const TASKS = [timelineTask("a", { runs: [timelineRun("implement", -2, null)] })];

function milestone(id: string, extra: Partial<MilestoneRead> = {}) {
  return {
    done_at: null,
    due_date: null,
    due_date_by: null,
    due_date_set_at: null,
    id,
    missing_tasks: [],
    name: id,
    order: 0,
    tasks: ["a"],
    updated_at: new Date(NOW).toISOString(),
    updated_by: { id: "architect", kind: "session" },
    ...extra,
  } as MilestoneRead;
}

function itemOf(extra: Partial<MilestoneRead>, forecast?: MilestoneForecast) {
  const one = milestone("m", extra);
  const planned = forecasts(TASKS, NOW);
  const [item] = milestoneItems(
    [one],
    TASKS,
    TASKS,
    planned,
    NOW,
    UTC,
    null,
    false,
    new Map(forecast === undefined ? [] : [["m", forecast]])
  );
  if (item === undefined) throw new Error("no item");
  return item;
}

function drawn(extra: Partial<MilestoneRead>, forecast?: MilestoneForecast) {
  return milestonePieces(itemOf(extra, forecast), DAYS).map((piece) =>
    piece.tone === undefined ? piece.text : `[${piece.tone}:${piece.text.trim()}]`
  );
}

const PAST = "2026-11-23";
const AHEAD = "2026-11-26";
const LATER = hoursFromNow(72);
const AT_LATER = Date.parse(LATER);

test("Late, in red, comes only once the due day is over, for a milestone that is not done", () => {
  expect(drawn({ due_date: PAST })).toEqual([`[failed:Late: due ${PAST}.]`, " No estimate."]);
  expect(drawn({ due_date: AHEAD })).toEqual([`Due ${AHEAD}.`, " No estimate."]);
  expect(milestoneLateness(itemOf({ due_date: PAST }), NOW)).toBe("late");
  expect(milestoneLateness(itemOf({ due_date: AHEAD }), NOW)).toBeUndefined();
  expect(
    milestoneLateness(itemOf({ done_at: hoursFromNow(-1), due_date: PAST }), NOW)
  ).toBeUndefined();
});

test("an owner's expected day later than the due day is red before the due day, and the milestone is likely late, not late", () => {
  expect(drawn({ due_date: AHEAD, expected_at: LATER })).toEqual([
    `Due ${AHEAD}.`,
    `[failed:Expected ${DAYS.day(AT_LATER)}.]`,
  ]);
  expect(milestoneLateness(itemOf({ due_date: AHEAD, expected_at: LATER }), NOW)).toBe(
    "likely_late"
  );
  expect(drawn({ due_date: "2026-11-28", expected_at: LATER })).toEqual([
    "Due 2026-11-28.",
    ` Expected ${DAYS.day(AT_LATER)}.`,
  ]);
});

test("a certain forecast later than the due day is red and likely late; an uncertain one and a missing one have no colour; the forecast comes after the owner's day", () => {
  const sure: MilestoneForecast = { at: AT_LATER, late: true };
  expect(drawn({ due_date: AHEAD, expected_at: hoursFromNow(30) }, sure)).toEqual([
    `Due ${AHEAD}.`,
    ` Expected ${DAYS.day(NOW + 30 * HOUR)}.`,
    `[failed:At the speed so far: ${weekday(AT_LATER)}.]`,
  ]);
  expect(milestoneLateness(itemOf({ due_date: AHEAD }, sure), NOW)).toBe("likely_late");
  const unsure: MilestoneForecast = { at: AT_LATER, late: false };
  expect(drawn({ due_date: AHEAD }, unsure).at(-1)).toBe(
    ` At the speed so far: ${weekday(AT_LATER)}.`
  );
  expect(milestoneLateness(itemOf({ due_date: AHEAD }, unsure), NOW)).toBeUndefined();
  expect(drawn({ due_date: AHEAD }, { missing: "1 linked issue unavailable" }).at(-1)).toBe(
    " No forecast: 1 linked issue unavailable."
  );
});

test("an owner's day that has passed has no colour while a due day is ahead, and without a due day it is red and counts as late", () => {
  const passed = hoursFromNow(-5);
  expect(drawn({ due_date: AHEAD, expected_at: passed })).toEqual([
    `Due ${AHEAD}.`,
    ` Expected ${DAYS.day(NOW - 5 * HOUR)}, not done.`,
  ]);
  expect(milestoneLateness(itemOf({ due_date: AHEAD, expected_at: passed }), NOW)).toBeUndefined();
  expect(drawn({ expected_at: passed })).toEqual([
    "No due day.",
    `[failed:Expected ${DAYS.day(NOW - 5 * HOUR)}, not done.]`,
  ]);
  expect(milestoneLateness(itemOf({ expected_at: passed }), NOW)).toBe("late");
});

test("the state comes first, then the due day, the owner's day and the forecast; a late milestone with a later owner's day and forecast is counted once, as late", () => {
  const sure: MilestoneForecast = { at: AT_LATER + 24 * HOUR, late: true };
  const extra: Partial<MilestoneRead> = {
    due_date: PAST,
    expected_at: LATER,
    status: "blocked",
    status_note: "Keys",
  };
  expect(drawn(extra, sure)).toEqual([
    "[blocked:Blocked:]",
    "[blocked:Keys.]",
    `[failed:Late: due ${PAST}.]`,
    `[failed:Expected ${DAYS.day(AT_LATER)}.]`,
    `[failed:At the speed so far: ${weekday(AT_LATER + 24 * HOUR)}.]`,
  ]);
  expect(milestoneLateness(itemOf(extra, sure), NOW)).toBe("late");
});

function weekday(at: number): string {
  return new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short", weekday: "short" })
    .formatToParts(at)
    .filter((part) => part.type !== "literal")
    .map((part) => part.value)
    .join(" ");
}
