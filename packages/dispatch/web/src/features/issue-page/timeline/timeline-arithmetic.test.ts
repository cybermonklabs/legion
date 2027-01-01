import { expect, test } from "bun:test";

import {
  agentCount,
  agentsAtOnce,
  changedAfter,
  DAY,
  firstZoom,
  forecasts,
  HOUR,
  hoursUsed,
  hoursWords,
  instant,
  needArrows,
  outputTimes,
  pullRequestMarks,
  runSpan,
  sentBack,
  taskState,
  taskTimes,
  timeWindow,
  waitsOnUnestimated,
} from "./timeline-arithmetic";
import {
  hoursFromNow,
  TIMELINE_NOW as NOW,
  pullRequest,
  timelineDocument,
  timelineRun,
  timelineTask,
} from "./timeline-fixture";

const at = (hours: number): number => NOW + hours * HOUR;

test("hours used merge runs that were open at once: two runs of 3 hours side by side count 3 hours", () => {
  const task = timelineTask("t1", {
    runs: [timelineRun("implement", -5, -2), timelineRun("test", -5, -2, { session_id: "other" })],
  });
  expect(hoursUsed(task, NOW)).toBe(3 * HOUR);
});

test("hours used count the time any run other than plan was open, a running run up to now", () => {
  const task = timelineTask("t1", {
    runs: [
      timelineRun("plan", -10, -6),
      timelineRun("implement", -6, -3),
      timelineRun("review", -4, -2),
      timelineRun("implement", -1, null),
    ],
  });
  expect(hoursUsed(task, NOW)).toBe(5 * HOUR);
});

test("a run with no start counts no time, and an ended run with no end counts none after its start", () => {
  const task = timelineTask("t1", {
    runs: [
      timelineRun("implement", null, -1),
      timelineRun("test", -3, null, { result: "passed" }),
      timelineRun("review", null, null),
    ],
  });
  expect(hoursUsed(task, NOW)).toBe(0);
  expect(runSpan(task.runs[1] ?? timelineRun("test", 0, 0), NOW)).toEqual({
    from: at(-3),
    to: at(-3),
  });
});

test("a run's span never ends before its start: a running run begun after now, or one ended before it began", () => {
  expect([
    runSpan(timelineRun("implement", 1, null), NOW),
    runSpan(timelineRun("test", -2, -3), NOW),
  ]).toEqual([
    { from: at(1), to: at(1) },
    { from: at(-2), to: at(-2) },
  ]);
});

test("a chain is forecast one task after the other from now", () => {
  const tasks = [
    timelineTask("t1", { estimate_minutes: 60 }),
    timelineTask("t2", { estimate_minutes: 90, needs: ["t1"] }),
    timelineTask("t3", { estimate_minutes: 30, needs: ["t2"] }),
  ];
  expect(Object.fromEntries(forecasts(tasks, NOW))).toEqual({
    t1: { from: NOW, to: at(1) },
    t2: { from: at(1), to: at(2.5) },
    t3: { from: at(2.5), to: at(3) },
  });
});

test("a task written before the task it needs is forecast as if written after it", () => {
  const need = timelineTask("t1", { estimate_minutes: 60 });
  const after = timelineTask("t2", { estimate_minutes: 30, needs: ["t1"] });
  const planned = { t1: { from: NOW, to: at(1) }, t2: { from: at(1), to: at(1.5) } };
  expect(Object.fromEntries(forecasts([after, need], NOW))).toEqual(planned);
  expect(Object.fromEntries(forecasts([need, after], NOW))).toEqual(planned);
});

test("parallel tasks start together, and a task that waits on both starts after the later", () => {
  const tasks = [
    timelineTask("t1", { estimate_minutes: 60 }),
    timelineTask("t2", { estimate_minutes: 120, needs: ["t1"] }),
    timelineTask("t3", { estimate_minutes: 60, needs: ["t1"] }),
    timelineTask("t4", { estimate_minutes: 60, needs: ["t2", "t3"] }),
  ];
  const planned = forecasts(tasks, NOW);
  expect([planned.get("t2"), planned.get("t3"), planned.get("t4")]).toEqual([
    { from: at(1), to: at(3) },
    { from: at(1), to: at(2) },
    { from: at(3), to: at(4) },
  ]);
});

test("a task under way has the rest of its estimate forecast, and one over its estimate has none left", () => {
  const tasks = [
    timelineTask("t1", { estimate_minutes: 180, runs: [timelineRun("implement", -1, null)] }),
    timelineTask("t2", { estimate_minutes: 60, runs: [timelineRun("implement", -3, -1)] }),
    timelineTask("t3", { estimate_minutes: 60, needs: ["t2"] }),
  ];
  expect(Object.fromEntries(forecasts(tasks, NOW))).toEqual({
    t1: { from: NOW, to: at(2) },
    t2: { from: NOW, to: NOW },
    t3: { from: NOW, to: at(1) },
  });
});

test("a task with no estimate has no forecast, and neither has a task that waits for it", () => {
  const tasks = [
    timelineTask("t1", { estimate_minutes: null }),
    timelineTask("t2", { estimate_minutes: 60, needs: ["t1"] }),
    timelineTask("t3", { estimate_minutes: 60 }),
  ];
  expect([...forecasts(tasks, NOW).keys()]).toEqual(["t3"]);
});

test("a task waits on one without an estimate through any open need, but not through a done one", () => {
  const tasks = [
    timelineTask("t1", { estimate_minutes: null }),
    timelineTask("t2", { needs: ["t1"] }),
    timelineTask("t3", { needs: ["t2"] }),
    timelineTask("t4", { done_at: hoursFromNow(-1), estimate_minutes: null }),
    timelineTask("t5", { needs: ["t4"] }),
    timelineTask("t6", { done_at: hoursFromNow(-1), needs: ["t1"] }),
    timelineTask("t7", { needs: ["t6", "x"] }),
    timelineTask("t8", { needs: ["t9"] }),
    timelineTask("t9", { needs: ["t8"] }),
    timelineTask("t10", { needs: ["x"] }),
    timelineTask("x", { estimate_minutes: null, in_plan: false }),
  ];
  expect([...waitsOnUnestimated(tasks)].sort()).toEqual(["t10", "t2", "t3", "t7"]);
});

test("a done task ends at its done time, and tasks not in the plan or in a cycle have no forecast", () => {
  const tasks = [
    timelineTask("t1", { done_at: hoursFromNow(-2) }),
    timelineTask("t2", { estimate_minutes: 60, needs: ["t1", "gone"] }),
    timelineTask("x", { estimate_minutes: null, in_plan: false }),
    timelineTask("a", { needs: ["b"] }),
    timelineTask("b", { needs: ["a"] }),
  ];
  expect(Object.fromEntries(forecasts(tasks, NOW))).toEqual({ t2: { from: NOW, to: at(1) } });
});

test("an arrow joins a task that has not started to the need it waits for", () => {
  const tasks = [
    timelineTask("t1", { estimate_minutes: 60 }),
    timelineTask("t2", { estimate_minutes: 60, needs: ["t1"] }),
    timelineTask("t3", { estimate_minutes: 60, needs: ["t1"], runs: [timelineRun("plan", -1, 0)] }),
  ];
  expect(needArrows(tasks, forecasts(tasks, NOW), NOW)).toEqual([
    { at: at(1), from: "t1", to: "t2" },
  ]);
});

test("an arrow is drawn only from a need forecast to end after now to a task that has a forecast", () => {
  const tasks = [
    timelineTask("y", { estimate_minutes: 60 }),
    timelineTask("w", { estimate_minutes: 30, needs: ["y"] }),
    timelineTask("x", { estimate_minutes: null, needs: ["y"] }),
    timelineTask("v", { estimate_minutes: null }),
    timelineTask("u", { estimate_minutes: 30, needs: ["v"] }),
    timelineTask("d", { done_at: hoursFromNow(-1) }),
    timelineTask("e", { estimate_minutes: 30, needs: ["d"] }),
    timelineTask("o", { estimate_minutes: 60, runs: [timelineRun("implement", -3, -1)] }),
    timelineTask("p", { estimate_minutes: 30, needs: ["o"] }),
  ];
  expect(needArrows(tasks, forecasts(tasks, NOW), NOW)).toEqual([
    { at: at(1), from: "y", to: "w" },
  ]);
});

test("sent back counts the failed test and review runs, and no other result or role", () => {
  const task = timelineTask("t1", {
    runs: [
      timelineRun("test", -6, -5, { result: "failed" }),
      timelineRun("review", -4, -3, { result: "failed" }),
      timelineRun("review", -3, -2, { result: "stopped" }),
      timelineRun("implement", -2, -1, { result: "failed" }),
      timelineRun("accept", -1, 0, { result: "failed" }),
    ],
  });
  expect(sentBack(task)).toBe(2);
});

test("a task's agents are its distinct sessions, and a run with no session is no agent", () => {
  const task = timelineTask("t1", {
    runs: [
      timelineRun("implement", -3, -2, { session_id: "one" }),
      timelineRun("implement", -2, -1, { session_id: "one" }),
      timelineRun("review", -1, null, { session_id: "two" }),
      timelineRun("merge", null, 0, { session_id: "" }),
    ],
  });
  expect(agentCount(task)).toBe(2);
});

test("the agents at once count every open run, a task's not in the plan among them", () => {
  const tasks = [
    timelineTask("t1", { runs: [timelineRun("implement", -2, null)] }),
    timelineTask("x", {
      estimate_minutes: null,
      in_plan: false,
      runs: [timelineRun("review", -1, null), timelineRun("test", -3, -2)],
    }),
  ];
  const agents = agentsAtOnce(tasks, at(-4), NOW);
  expect([agents.open, agents.most]).toEqual([2, 2]);
  expect(agents.slices.at(-1)?.roles).toEqual(
    new Map([
      ["implement", 1],
      ["review", 1],
    ])
  );
});

test("a task's state is done from its done time, under way from its first run, else not started", () => {
  expect(
    [
      timelineTask("a", { done_at: hoursFromNow(-1) }),
      timelineTask("b", { runs: [timelineRun("implement", -1, null)] }),
      timelineTask("c"),
    ].map(taskState)
  ).toEqual(["done", "under_way", "not_started"]);
});

test("a pull request waits from its opening to its first review, is open until its merge, and marks the merge", () => {
  expect(
    pullRequestMarks(
      pullRequest(1, {
        first_review_at: hoursFromNow(-3),
        merged_at: hoursFromNow(-1),
        opened_at: hoursFromNow(-5),
        state: "merged",
      }),
      NOW
    )
  ).toEqual({
    merged: at(-1),
    open: { from: at(-3), to: at(-1) },
    waits: { from: at(-5), to: at(-3) },
  });
});

test("a pull request waits up to now only while it awaits its first review, and a review of no known time leaves it open throughout", () => {
  expect(
    [true, false].map((awaits) =>
      pullRequestMarks(
        pullRequest(6, { awaits_first_review: awaits, opened_at: hoursFromNow(-4) }),
        NOW
      )
    )
  ).toEqual([{ waits: { from: at(-4), to: NOW } }, { open: { from: at(-4), to: NOW } }]);
});

test("each null time of a pull request drops its mark, and one with no time at all draws nothing", () => {
  expect(pullRequestMarks(pullRequest(2, { opened_at: null }), NOW)).toEqual({});
  expect(
    pullRequestMarks(pullRequest(3, { first_review_at: hoursFromNow(-1), opened_at: null }), NOW)
  ).toEqual({ open: { from: at(-1), to: NOW } });
  expect(
    pullRequestMarks(
      pullRequest(4, { closed_at: null, merged_at: null, opened_at: null, state: "closed" }),
      NOW
    )
  ).toEqual({});
});

test("a null time is no instant, and the times of a task and of a pull request leave each null out", () => {
  const task = timelineTask("t1", {
    done_at: null,
    runs: [timelineRun("implement", null, null), timelineRun("test", -2, null)],
  });
  expect([instant(null), instant("not a time")]).toEqual([undefined, undefined]);
  expect(taskTimes(task)).toEqual([at(-2)]);
  expect(outputTimes(pullRequest(5, { opened_at: null }))).toEqual([]);
  expect(outputTimes(timelineDocument("spec.md", -3))).toEqual([at(-3)]);
});

test("a task changed within the window when any of its times is at or after the cut", () => {
  expect([changedAfter([at(-30)], at(-24)), changedAfter([at(-30), at(-24)], at(-24))]).toEqual([
    false,
    true,
  ]);
});

test("the first zoom is 4 days where the work spans more than four days, else All", () => {
  expect([
    firstZoom([], NOW),
    firstZoom([NOW - 4 * DAY], NOW),
    firstZoom([NOW - 4 * DAY - 1, at(-1)], NOW),
  ]).toEqual(["all", "all", "four_days"]);
});

test("All spans from a third of a day before the first time to the last end, and 4 days from four days back", () => {
  const all = timeWindow([at(-24)], [at(6)], NOW, "all");
  expect(all.from).toBe(at(-32));
  expect(all.to).toBeCloseTo(at(6) + 38 * HOUR * 0.03);
  const fourDays = timeWindow([at(-240)], [at(200)], NOW, "four_days");
  expect(fourDays.from).toBe(NOW - 4 * DAY);
  expect(fourDays.to).toBeCloseTo(NOW + 4 * DAY + 8 * DAY * 0.03);
});

test("hours read in minutes under an hour, tenths under ten hours, and whole hours above", () => {
  expect([45 * 60_000, 7.34 * HOUR, 17.2 * HOUR].map(hoursWords)).toEqual(["45m", "7.3h", "17h"]);
});
