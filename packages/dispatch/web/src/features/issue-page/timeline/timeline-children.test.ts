import { expect, test } from "bun:test";
import type {
  TimelineChildIssue,
  TimelineChildStatusSpan,
} from "@legion/contracts/dispatch-api-v2";
import { HOUR, wallClock } from "../plan-filter/gantt-time";
import {
  childGroup,
  childGroups,
  childTimes,
  closeDays,
  inStatusSince,
  longInStatus,
  STATUS_LIMIT,
  startedAt,
  statusSpans,
} from "./timeline-children";
import { childIssue, hoursFromNow, TIMELINE_NOW as NOW, statusSpan } from "./timeline-fixture";

const at = (hours: number): number => NOW + hours * HOUR;

test("only a child done or closed has finished, todo, backlog, triage and icebox have not started, and every other status has started, retro and a status the page does not know too", () => {
  const group = (status: string, closed: string | null = null) =>
    // "anything" is a status the set does not hold, which an older server may still send.
    childGroup({ closed_at: closed, status: status as TimelineChildIssue["status"] });
  expect(
    ["in_progress", "testing", "needs_review", "retro", "anything"].map((status) => group(status))
  ).toEqual(["moving", "moving", "moving", "moving", "moving"]);
  expect(["todo", "backlog", "triage", "icebox"].map((status) => group(status))).toEqual([
    "waiting",
    "waiting",
    "waiting",
    "waiting",
  ]);
  expect(
    ["done", "retro", "todo"].map((status, index) =>
      group(status, index === 0 ? null : hoursFromNow(-1))
    )
  ).toEqual(["finished", "finished", "finished"]);
});

test("moving children go longest in their present status first, the ones without a time last by key as numbers; not started go todo, backlog, triage, icebox; finished go newest close first", () => {
  const children = [
    childIssue("A-1", "needs_review", { spans: [statusSpan("needs_review", -30, null)] }),
    childIssue("A-10", "in_progress"),
    childIssue("A-2", "testing", {
      spans: [statusSpan("in_progress", -400, -300), statusSpan("testing", -300, null)],
    }),
    childIssue("A-3", "in_progress", { spans: null }),
    childIssue("B-3", "icebox"),
    childIssue("B-1", "backlog"),
    childIssue("B-4", "triage"),
    childIssue("B-2", "todo"),
    childIssue("C-3", "retro"),
    childIssue("C-2", "done", { closed_at: hoursFromNow(-50) }),
    childIssue("C-10", "done", { closed_at: hoursFromNow(-5) }),
    childIssue("C-1", "done", { closed_at: hoursFromNow(-5) }),
  ];
  const groups = childGroups(children, NOW);
  expect(groups.moving.map((child) => child.key)).toEqual(["A-2", "A-1", "A-3", "A-10", "C-3"]);
  expect(groups.waiting.map((child) => child.key)).toEqual(["B-2", "B-1", "B-4", "B-3"]);
  expect(groups.finished.map((child) => child.key)).toEqual(["C-1", "C-10", "C-2"]);
  expect([...childTimes(groups, NOW)].sort((one, other) => one - other)).toEqual([
    at(-400),
    at(-300),
    at(-50),
    at(-30),
    at(-5),
    at(-5),
  ]);
});

test("the time in the present status starts at the last span of that status while it is open, an open span ends now, and an ended span or no span of it gives no time", () => {
  const back = childIssue("A-1", "testing", {
    spans: [
      statusSpan("testing", -100, -90),
      statusSpan("needs_review", -90, -80),
      statusSpan("testing", -80, null),
    ],
  });
  expect(inStatusSince(back, NOW)).toBe(at(-80));
  expect(statusSpans(back, NOW).map((span) => [span.from, span.to, span.open])).toEqual([
    [at(-100), at(-90), false],
    [at(-90), at(-80), false],
    [at(-80), NOW, true],
  ]);
  const other = childIssue("A-2", "needs_review", {
    spans: [statusSpan("in_progress", -10, null)],
  });
  expect(inStatusSince(other, NOW)).toBeUndefined();
  const ended = childIssue("A-4", "testing", { spans: [statusSpan("testing", -168, -160)] });
  expect(inStatusSince(ended, NOW)).toBeUndefined();
  expect(inStatusSince(childIssue("A-3", "testing", { spans: null }), NOW)).toBeUndefined();
  expect(statusSpans(childIssue("A-3", "testing", { spans: null }), NOW)).toEqual([]);
});

test("the time in a status counts from the start of its last stretch: a gap under an hour does not end the stretch, and a gap of an hour or more or another status between does, the 4-day mark with it", () => {
  const SECOND = 1 / 3600;
  const child = (gap: number, between?: TimelineChildStatusSpan["status"]) =>
    childIssue("A-1", "needs_review", {
      spans: [
        statusSpan("needs_review", -300, -2 - gap),
        ...(between === undefined ? [] : [statusSpan(between, -2 - gap, -2)]),
        statusSpan("needs_review", -2, null),
      ],
    });
  expect(
    [child(SECOND), child(1), child(1.5), child(SECOND, "testing")].map((one) =>
      inStatusSince(one, NOW)
    )
  ).toEqual([at(-300), at(-2), at(-2), at(-2)]);
  expect([longInStatus(child(SECOND), NOW), longInStatus(child(1.5), NOW)]).toEqual([true, false]);
});

test("close days count the finished children closed on each local day, from the first day on, and skip the ones with no close", () => {
  const days = closeDays(
    [
      childIssue("C-1", "done", { closed_at: hoursFromNow(-5) }),
      childIssue("C-2", "done", { closed_at: hoursFromNow(-50) }),
      childIssue("C-3", "retro"),
      childIssue("C-4", "done", { closed_at: hoursFromNow(-18) }),
    ],
    wallClock("UTC")
  );
  expect(days.map((day) => [new Date(day.from).toISOString(), day.count])).toEqual([
    ["2026-11-22T00:00:00.000Z", 1],
    ["2026-11-24T00:00:00.000Z", 2],
  ]);
  expect(days.map((day) => day.to - day.from)).toEqual([24 * HOUR, 24 * HOUR]);
});

test("a moving child is long in its status past 4 days in it, not at exactly 4 days, and a child not moving or without a time never is", () => {
  const since = (hours: number, status: TimelineChildStatusSpan["status"] = "testing") =>
    childIssue("A-1", status, { spans: [statusSpan(status, hours, null)] });
  expect(STATUS_LIMIT).toBe(96 * HOUR);
  expect(longInStatus(since(-96.5), NOW)).toBe(true);
  expect(longInStatus(since(-96), NOW)).toBe(false);
  expect(longInStatus(since(-200, "needs_review"), NOW)).toBe(true);
  expect(longInStatus(since(-200, "in_progress"), NOW)).toBe(true);
  expect(
    longInStatus(childIssue("B-1", "todo", { spans: [statusSpan("testing", -200, -150)] }), NOW)
  ).toBe(false);
  expect(longInStatus(childIssue("A-2", "testing", { spans: null }), NOW)).toBe(false);
  expect(
    longInStatus(childIssue("A-4", "testing", { spans: [statusSpan("testing", -168, -160)] }), NOW)
  ).toBe(false);
  expect(longInStatus(childIssue("A-3", "testing"), NOW)).toBe(false);
});

test("a child started where its first status span began, and a child with no span has no start", () => {
  const start = (spans: TimelineChildStatusSpan[]) =>
    startedAt(childIssue("A-1", "testing", { spans }), NOW);
  expect(start([statusSpan("in_progress", -10, -6), statusSpan("testing", -6, null)])).toBe(
    at(-10)
  );
  expect(start([statusSpan("testing", -3, null), statusSpan("needs_review", -8, -3)])).toBe(at(-8));
  expect(start([])).toBeUndefined();
});
