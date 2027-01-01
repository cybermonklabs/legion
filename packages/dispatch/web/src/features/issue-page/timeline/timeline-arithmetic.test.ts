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
  pastDue,
  pullRequestMarks,
  runLanes,
  runSpan,
  sentBack,
  taskState,
  taskTimes,
  timeWindow,
  undatedTasks,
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

test("a task waits on the nearest task without an estimate or outside the plan through any open need, but not through a done one", () => {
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
    timelineTask("y", { estimate_minutes: null }),
    timelineTask("t11", { needs: ["y", "t3"] }),
  ];
  const undated = undatedTasks(tasks);
  expect([...undated.keys()].sort().map((key) => [key, undated.get(key)])).toEqual([
    ["t10", { cause: "x", kind: "outside" }],
    ["t11", { cause: "y", kind: "estimate" }],
    ["t2", { cause: "t1", kind: "estimate" }],
    ["t3", { cause: "t1", kind: "estimate" }],
    ["t7", { cause: "x", kind: "outside" }],
    ["t8", { kind: "circle", next: "t9" }],
    ["t9", { kind: "circle", next: "t8" }],
  ]);
});

test("a task that needs itself has no forecast and waits for itself, with no estimate too, as a circle of any length does", () => {
  const tasks = [
    timelineTask("future", { label: "Future", needs: ["future"] }),
    timelineTask("lone", { estimate_minutes: null, label: "Lone", needs: ["lone"] }),
    timelineTask("a", { label: "Build", needs: ["c"] }),
    timelineTask("b", { label: "Check", needs: ["a"] }),
    timelineTask("c", { label: "Ship", needs: ["b"] }),
    timelineTask("after", { needs: ["a"] }),
    timelineTask("free", {}),
  ];
  expect([...forecasts(tasks, NOW).keys()]).toEqual(["free"]);
  expect(Object.fromEntries(undatedTasks(tasks))).toEqual({
    a: { kind: "circle", next: "c" },
    after: { cause: "a", kind: "date" },
    b: { kind: "circle", next: "a" },
    c: { kind: "circle", next: "b" },
    future: { kind: "itself" },
    lone: { kind: "itself" },
  });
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

test("one arrow goes to the start of the bar of each task that waits, from the forecast end of the unfinished need that ends last", () => {
  const tasks = [
    timelineTask("late", { estimate_minutes: 60, needs: ["first", "second"] }),
    timelineTask("first", { estimate_minutes: 45 }),
    timelineTask("second", { estimate_minutes: 60 }),
    timelineTask("started", { needs: ["first"], runs: [timelineRun("plan", -1, 0)] }),
    timelineTask("x", { estimate_minutes: null, needs: ["second", "second"] }),
  ];
  expect(needArrows(tasks, forecasts(tasks, NOW))).toEqual([
    { at: at(1), from: "second", start: at(1), to: "late" },
    { at: at(0.75), from: "first", start: at(0.75), to: "started" },
  ]);
});

test("no arrow comes from a done need, to a done task, from a task to itself or from a task the read lacks, and none goes to a task with no bar; a need over its estimate points from now", () => {
  const tasks = [
    timelineTask("v", { estimate_minutes: null }),
    timelineTask("u", { estimate_minutes: 30, needs: ["v", "gone"] }),
    timelineTask("d", { done_at: hoursFromNow(-1) }),
    timelineTask("e", { estimate_minutes: 30, needs: ["d"] }),
    timelineTask("f", { done_at: hoursFromNow(-1), needs: ["v"] }),
    timelineTask("s", { needs: ["s"] }),
    timelineTask("over", { runs: [timelineRun("implement", -2, null)] }),
    timelineTask("next", { estimate_minutes: 30, needs: ["over"] }),
    timelineTask("spent", { needs: ["next"], runs: [timelineRun("implement", -3, -1)] }),
  ];
  expect(needArrows(tasks, forecasts(tasks, NOW))).toEqual([
    { at: NOW, from: "over", start: NOW, to: "next" },
  ]);
});

test("a forecast's part after the due date is past due, and one that ends by then has none", () => {
  expect([
    pastDue({ from: at(1), to: at(5) }, at(3)),
    pastDue({ from: at(4), to: at(5) }, at(3)),
    pastDue({ from: at(1), to: at(3) }, at(3)),
    pastDue({ from: at(1), to: at(5) }, undefined),
    pastDue(undefined, at(3)),
  ]).toEqual([
    { from: at(3), to: at(5) },
    { from: at(4), to: at(5) },
    undefined,
    undefined,
    undefined,
  ]);
});

test("runs that overlap share the row's height in lanes, and runs that only touch keep the whole height", () => {
  expect(
    runLanes([
      { from: at(-5), to: at(-3) },
      { from: at(-4), to: at(-2) },
      { from: at(-3.5), to: at(-3.2) },
      { from: at(-2), to: at(-1) },
      { from: at(-1), to: at(-1) },
      { from: at(-1), to: at(-1) },
    ])
  ).toEqual([
    { lane: 0, lanes: 3 },
    { lane: 1, lanes: 3 },
    { lane: 2, lanes: 3 },
    { lane: 0, lanes: 1 },
    { lane: 0, lanes: 2 },
    { lane: 1, lanes: 2 },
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
  const agents = agentsAtOnce(tasks, at(-4), NOW, NOW);
  expect([agents.open, agents.most]).toEqual([2, 2]);
  expect(agents.slices.at(-1)?.roles).toEqual(
    new Map([
      ["implement", 1],
      ["review", 1],
    ])
  );
});

const MINUTES = 1 / 60;

test("up to is the most agents at one moment, for an overlap shorter than a slice too", () => {
  const tasks = [
    timelineTask("t1", {
      runs: [
        timelineRun("implement", -12 * MINUTES, -7 * MINUTES),
        timelineRun("test", -10 * MINUTES, -5 * MINUTES),
      ],
    }),
  ];
  const agents = agentsAtOnce(tasks, at(-4), NOW, NOW);
  expect([agents.open, agents.most]).toEqual([0, 2]);
  expect(agents.slices.at(-1)).toMatchObject({
    roles: new Map([
      ["implement", 1],
      ["test", 1],
    ]),
    total: 2,
  });
});

test("runs that only touch are never at once", () => {
  const tasks = [
    timelineTask("t1", {
      runs: [timelineRun("implement", -3, -2), timelineRun("test", -2, -1)],
    }),
  ];
  const agents = agentsAtOnce(tasks, at(-4), NOW, NOW);
  expect([agents.most, ...agents.slices.map((slice) => slice.total)]).toEqual([
    1, 0, 0, 1, 1, 1, 1, 0, 0,
  ]);
});

test("a run with no end works up to now, and now counts the agents working at this moment", () => {
  const tasks = [
    timelineTask("t1", {
      runs: [timelineRun("implement", -1, null), timelineRun("test", -0.5, -0.25)],
    }),
    timelineTask("t2", { runs: [timelineRun("review", -3, -2)] }),
  ];
  const agents = agentsAtOnce(tasks, at(-4), NOW, NOW);
  expect([agents.open, agents.most]).toEqual([1, 2]);
  expect(agents.slices.map((slice) => slice.total)).toEqual([0, 0, 1, 1, 0, 0, 1, 2]);
});

test("up to is the same whatever span the zoom draws", () => {
  const tasks = [
    timelineTask("t1", {
      runs: [timelineRun("implement", -120, -118), timelineRun("test", -119, -117)],
    }),
    timelineTask("t2", { runs: [timelineRun("review", -2, -1)] }),
  ];
  const zoomed = agentsAtOnce(tasks, at(-96), NOW, NOW);
  expect([zoomed.most, agentsAtOnce(tasks, at(-121), NOW, NOW).most]).toEqual([2, 2]);
  expect(Math.max(...zoomed.slices.map((slice) => slice.total))).toBe(1);
});

test("a run that starts after now is not at work now and not among the most at once", () => {
  const tasks = [
    timelineTask("t1", { runs: [timelineRun("implement", 0.5, null, { session_id: "later" })] }),
  ];
  expect(agentsAtOnce(tasks, at(-4), NOW, NOW)).toMatchObject({ hours: 0, most: 0, open: 0 });
});

test("the agents' hours count each session's open time once, in every role, and no run without a session", () => {
  const tasks = [
    timelineTask("t1", {
      runs: [
        timelineRun("plan", -4, -3, { session_id: "one" }),
        timelineRun("implement", -3.5, -2, { session_id: "one" }),
        timelineRun("test", -1, null, { session_id: "two" }),
        timelineRun("review", -2, -1, { session_id: "" }),
      ],
    }),
  ];
  expect(agentsAtOnce(tasks, at(-4), NOW, NOW).hours).toBe(3 * HOUR);
});

test("one agent in two runs at once is one agent, and a run with no session is none", () => {
  const tasks = [
    timelineTask("t1", {
      runs: [
        timelineRun("implement", -2, null, { session_id: "one" }),
        timelineRun("test", -1.5, null, { session_id: "one" }),
        timelineRun("review", -1.5, null, { session_id: "" }),
      ],
    }),
  ];
  const agents = agentsAtOnce(tasks, at(-4), NOW, NOW);
  expect([agents.open, agents.most]).toEqual([1, 1]);
  expect(agents.slices.at(-1)?.roles).toEqual(new Map([["test", 1]]));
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

test("the first zoom is 4 days where the work spans more than four days and a run was open in the last four, else 2 weeks by the same rule, else All", () => {
  const ran = (...spans: readonly (readonly [number, number | null])[]) =>
    spans.map(([from, to], index) =>
      timelineTask(`t${index}`, { runs: [timelineRun("implement", from, to)] })
    );
  expect([
    firstZoom([], [], NOW),
    firstZoom(ran([-96, -95]), [], NOW),
    firstZoom(ran([-97, -1]), [], NOW),
    firstZoom(ran([-240, -120]), [], NOW),
    firstZoom(ran([-480, -456], [-144, -120]), [], NOW),
    firstZoom(ran([-720, -480]), [], NOW),
    firstZoom(ran([-120, null]), [], NOW),
    firstZoom(ran([-2, -1]), [timelineDocument("old.md", -480)], NOW),
    firstZoom([], [timelineDocument("old.md", -480)], NOW),
  ]).toEqual([
    "all",
    "all",
    "four_days",
    "all",
    "two_weeks",
    "all",
    "four_days",
    "four_days",
    "all",
  ]);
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
  expect([HOUR - 1_000, 59.4 * 60_000].map(hoursWords)).toEqual(["1h", "59m"]);
});
