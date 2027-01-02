import { expect, test } from "bun:test";

import { dayEnd, HOUR, wallClock } from "../plan-filter/gantt-time";
import { daysLate, type MilestoneFacts, milestoneStanding } from "./milestone-standing";
import { finishOf, forecasts } from "./timeline-arithmetic";
import {
  childTask,
  hoursFromNow,
  TIMELINE_NOW as NOW,
  timelineRun,
  timelineTask,
} from "./timeline-fixture";

const at = (hours: number): number => NOW + hours * HOUR;
const UTC = wallClock("UTC");
const RATIO = { median: 1, project: "CORE", q25: 0.5, q75: 2, tasks: 18 };

function milestone(extra: Partial<MilestoneFacts> = {}): MilestoneFacts {
  return { done_at: null, due_date: null, missing_tasks: [], tasks: [], ...extra };
}

test("an open milestone takes its finish from the forecast of all the tasks, with lateness against the end of its due day", () => {
  const a = timelineTask("a", { estimate_minutes: 10 * 60 });
  const b = timelineTask("b", { estimate_minutes: 10 * 60, needs: ["a"] });
  const tasks = [a, b];
  const planned = forecasts(tasks, NOW, RATIO);
  const standing = milestoneStanding(
    milestone({ due_date: "2026-11-25", tasks: ["b"] }),
    tasks,
    planned,
    NOW,
    UTC,
    RATIO
  );
  const due = dayEnd("2026-11-25", UTC);
  expect(due).toBe(Date.parse("2026-11-26T00:00:00Z"));
  expect(standing.due).toBe(due);
  expect(standing.state).toEqual({
    finish: finishOf(tasks, planned, due, NOW, RATIO, false, [b]),
    kind: "open",
  });
  expect(standing.state).toMatchObject({
    finish: { at: at(20), early: at(10), last: at(40), lateness: "may_be_late" },
  });
  expect(standing.found.map((task) => task.key)).toEqual(["b"]);
});

test("a milestone with tasks in the plan that the timeline did not read has no finish, and tasks no longer in the plan count apart", () => {
  const b = timelineTask("b", { estimate_minutes: 60 });
  const tasks = [b];
  const planned = forecasts(tasks, NOW);
  const unread = milestoneStanding(milestone({ tasks: ["b", "z"] }), tasks, planned, NOW, UTC);
  expect(unread).toMatchObject({
    missing: 0,
    state: { finish: undefined, kind: "open" },
    unseen: 1,
  });
  const removed = milestoneStanding(
    milestone({ missing_tasks: ["z"], tasks: ["b", "z"] }),
    tasks,
    planned,
    NOW,
    UTC
  );
  expect(removed).toMatchObject({ missing: 1, state: { kind: "open" }, unseen: 0 });
  expect(removed.state).toMatchObject({ finish: { at: at(1) } });
});

test("a milestone counts only the issue's own tasks, never a child's task", () => {
  const tasks = [timelineTask("b", { estimate_minutes: 60 }), childTask("CHILD-2", "b")];
  const standing = milestoneStanding(
    milestone({ tasks: ["b", "CHILD-2/b"] }),
    tasks,
    forecasts(tasks, NOW),
    NOW,
    UTC
  );
  expect(standing.found.map((task) => task.key)).toEqual(["b"]);
  expect(standing.unseen).toBe(1);
});

test("a milestone marked done is late by whole days in the reader's zone, and on or before its due day not late", () => {
  const stand = (done_at: string, due_date: string | null, zone = "UTC") =>
    milestoneStanding(
      milestone({ done_at, due_date, tasks: [] }),
      [],
      new Map(),
      NOW,
      wallClock(zone)
    ).state;
  expect(stand("2026-11-27T02:00:00Z", "2026-11-25")).toEqual({
    at: Date.parse("2026-11-27T02:00:00Z"),
    daysLate: 2,
    kind: "done",
  });
  expect(stand("2026-11-27T02:00:00Z", "2026-11-25", "America/Los_Angeles")).toMatchObject({
    daysLate: 1,
  });
  expect(stand("2026-11-25T23:59:00Z", "2026-11-25")).toMatchObject({ daysLate: 0 });
  expect(stand("2026-11-20T10:00:00Z", "2026-11-25")).toMatchObject({ daysLate: 0 });
  expect(stand("2026-11-27T02:00:00Z", null)).toMatchObject({ daysLate: 0, kind: "done" });
});

test("a milestone whose tasks are all finished but that is not marked done is finished, and one with an unread task stays open", () => {
  const a = timelineTask("a", {
    done_at: hoursFromNow(-1),
    runs: [timelineRun("implement", -3, -1)],
  });
  const finished = milestoneStanding(milestone({ tasks: ["a"] }), [a], new Map(), NOW, UTC);
  expect(finished.state).toEqual({ from: "tasks", kind: "finished" });
  expect(finished.done).toBe(1);
  const unread = milestoneStanding(milestone({ tasks: ["a", "z"] }), [a], new Map(), NOW, UTC);
  expect(unread.state).toEqual({ finish: undefined, kind: "open" });
});

test("a milestone with no task in the plan is empty", () => {
  expect(milestoneStanding(milestone(), [], new Map(), NOW, UTC).state).toEqual({ kind: "empty" });
  expect(
    milestoneStanding(milestone({ missing_tasks: ["z"], tasks: ["z"] }), [], new Map(), NOW, UTC)
      .state
  ).toEqual({ kind: "empty" });
});

test("a milestone's hours add its tasks' hours used and expected, and count the tasks without an estimate", () => {
  const a = timelineTask("a", {
    done_at: hoursFromNow(-2),
    estimate_minutes: 60,
    runs: [timelineRun("implement", -4, -2)],
  });
  const b = timelineTask("b", {
    estimate_minutes: null,
    runs: [timelineRun("implement", -1, null)],
  });
  const c = timelineTask("c", { estimate_minutes: 90 });
  const tasks = [a, b, c];
  const standing = milestoneStanding(
    milestone({ tasks: ["a", "b", "c"] }),
    tasks,
    forecasts(tasks, NOW, RATIO),
    NOW,
    UTC,
    { ...RATIO, median: 2 }
  );
  expect(standing).toMatchObject({ done: 1, expected: 300, unestimated: 1, used: 3 * HOUR });
});

test("days late count whole days also for a year below 100", () => {
  expect(daysLate(Date.parse("0100-01-01T03:00:00Z"), "0099-12-31", UTC)).toBe(1);
  expect(daysLate(Date.parse("2027-01-01T03:00:00Z"), "2026-12-31", UTC)).toBe(1);
});

test("a milestone's finish may come sooner, as the issue's does, when a run that its tasks wait on has a result and no end", () => {
  const a = timelineTask("a", {
    estimate_minutes: 4 * 60,
    runs: [timelineRun("implement", -6, null, { result: "passed" })],
  });
  const b = timelineTask("b", { estimate_minutes: 4 * 60, needs: ["a"] });
  const tasks = [a, b];
  const planned = forecasts(tasks, NOW);
  const due = dayEnd("2026-11-24", UTC);
  const issue = finishOf(tasks, planned, due, NOW);
  const standing = milestoneStanding(
    milestone({ due_date: "2026-11-24", tasks: ["b"] }),
    tasks,
    planned,
    NOW,
    UTC
  );
  expect(issue?.sooner).toBe(true);
  expect(standing.state).toMatchObject({
    finish: { lateness: issue?.lateness, sooner: true },
    kind: "open",
  });
});
