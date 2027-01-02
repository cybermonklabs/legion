import { expect, test } from "bun:test";
import type { TimelineRun, TimelineTask } from "@legion/contracts/dispatch-api-v2";

import { HOUR, MINUTE } from "../plan-filter/gantt-time";
import {
  type AgentsAtOnce,
  agentCount,
  agentsAtOnce,
  changedAfter,
  countedRuns,
  DAY,
  endNotKnown,
  expectedMinutes,
  finishOf,
  firstZoom,
  foldRuns,
  forecasts,
  freedBy,
  hoursUsed,
  hoursWords,
  idleSince,
  instant,
  isDone,
  issueFinish,
  lateChain,
  latenessOf,
  mostAtOnce,
  needArrows,
  openNeeds,
  outputColumns,
  outputTimes,
  pullRequestMarks,
  runLanes,
  runOpen,
  runSpan,
  sendsBack,
  sentBack,
  slotHolders,
  taskCounts,
  taskState,
  taskTimes,
  timelineTaskId,
  timelineTasks,
  timeWindow,
  undatedTasks,
  waitingOn,
  waitsFor,
} from "./timeline-arithmetic";
import {
  childIssue,
  childTask,
  hoursFromNow,
  TIMELINE_NOW as NOW,
  pullRequest,
  timelineDocument,
  timelineRead,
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

test("a run with no start counts no time, and a run with a result and no end is over with its end not known: no span, no time, not open, no quiet time from it", () => {
  const unended = timelineRun("test", -300, null, { result: "passed" });
  const stopped = timelineRun("implement", -200, null, { result: "stopped" });
  const task = timelineTask("t1", {
    runs: [timelineRun("implement", null, -1), unended, timelineRun("review", null, null)],
  });
  expect(hoursUsed(task, NOW)).toBe(0);
  expect([runSpan(unended, NOW), runSpan(stopped, NOW)]).toEqual([undefined, undefined]);
  expect(
    [
      unended,
      stopped,
      timelineRun("test", -3, null),
      timelineRun("test", -3, -2),
      timelineRun("test", null, null, { result: "passed" }),
    ].map(endNotKnown)
  ).toEqual([true, true, false, false, false]);
  expect([runOpen(unended), runOpen(stopped)]).toEqual([false, false]);
  const known = timelineRun("implement", -400, -390);
  expect(hoursUsed(timelineTask("t", { runs: [known, unended] }), NOW)).toBe(10 * HOUR);
  expect(idleSince(timelineTask("t", { runs: [known, unended] }), NOW)).toBeUndefined();
  expect(idleSince(timelineTask("t", { runs: [known, stopped] }), NOW)).toBeUndefined();
  expect(
    idleSince(
      timelineTask("t", {
        runs: [known, timelineRun("plan", -300, null, { result: "passed" })],
      }),
      NOW
    )
  ).toBe(at(-390));
  expect(agentsAtOnce([timelineTask("t", { runs: [unended] })], at(-400), NOW, NOW)).toMatchObject({
    hours: 0,
    most: 0,
    open: 0,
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

test("tasks start together up to the most this issue has had under way at once, in step order, and a task that waits on two starts after the later", () => {
  const tasks = [
    timelineTask("p1", { done_at: hoursFromNow(-3), runs: [timelineRun("implement", -6, -3)] }),
    timelineTask("p2", { done_at: hoursFromNow(-3), runs: [timelineRun("implement", -5, -3)] }),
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
  const three = [
    ...tasks.slice(0, 2),
    timelineTask("a", { estimate_minutes: 60 }),
    timelineTask("b", { estimate_minutes: 120 }),
    timelineTask("c", { estimate_minutes: 30 }),
  ];
  expect(Object.fromEntries(forecasts(three, NOW))).toEqual({
    a: { from: NOW, to: at(1) },
    b: { from: NOW, to: at(2) },
    c: { from: at(1), to: at(1.5) },
  });
});

test("a task with a run open goes on with the rest of its expected hours, and the others wait for a free place in step order; one over its estimate has none left", () => {
  const tasks = [
    timelineTask("t1", { estimate_minutes: 180, runs: [timelineRun("implement", -1, null)] }),
    timelineTask("t2", { estimate_minutes: 60, runs: [timelineRun("implement", -3, -1)] }),
    timelineTask("t3", { estimate_minutes: 60, needs: ["t2"] }),
  ];
  expect(Object.fromEntries(forecasts(tasks, NOW))).toEqual({
    t1: { from: NOW, to: at(2) },
    t2: { from: at(2), to: at(2) },
    t3: { from: at(2), to: at(3) },
  });
});

test("expected hours are the estimate times the project's median overrun, and without history the estimate as written", () => {
  const ratio = { median: 3.3, project: "OSSV", q25: 1.5, q75: 6, tasks: 40 };
  const tasks = [
    timelineTask("t1", { estimate_minutes: 60, runs: [timelineRun("implement", -1, null)] }),
    timelineTask("t2", { estimate_minutes: null }),
  ];
  expect([
    expectedMinutes(tasks[0] ?? timelineTask("x"), ratio),
    expectedMinutes(tasks[0] ?? timelineTask("x"), null),
  ]).toEqual([198, 60]);
  expect(expectedMinutes(tasks[1] ?? timelineTask("x"), ratio)).toBeUndefined();
  expect(forecasts(tasks, NOW, ratio).get("t1")).toEqual({ from: NOW, to: NOW + 138 * MINUTE });
});

test("the most tasks at once counts tasks, not runs, and no planning; at least 1", () => {
  expect(
    [
      [],
      [
        timelineTask("a", { runs: [timelineRun("plan", -3, -1)] }),
        timelineTask("b", { runs: [timelineRun("plan", -3, -1)] }),
      ],
      [
        timelineTask("a", {
          runs: [timelineRun("implement", -5, -3), timelineRun("test", -4, -2)],
        }),
        timelineTask("b", { runs: [timelineRun("implement", -4, -1)] }),
        timelineTask("c", { runs: [timelineRun("review", -1, null)] }),
      ],
      [
        timelineTask("a", { runs: [timelineRun("implement", -5, -3)] }),
        timelineTask("b", { runs: [timelineRun("implement", -3, -1)] }),
      ],
    ].map((tasks) => mostAtOnce(tasks, NOW))
  ).toEqual([1, 1, 2, 1]);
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

test("each unfinished need sends an arrow from its forecast end to the start of the bar of the task that waits, and the one that ends last is marked last", () => {
  const tasks = [
    timelineTask("late", { estimate_minutes: 60, needs: ["first", "second"] }),
    timelineTask("first", { estimate_minutes: 45 }),
    timelineTask("second", { estimate_minutes: 60 }),
    timelineTask("started", { needs: ["first"], runs: [timelineRun("plan", -1, 0)] }),
    timelineTask("x", { estimate_minutes: null, needs: ["second", "second"] }),
  ];
  expect(needArrows(tasks, forecasts(tasks, NOW))).toEqual([
    { at: at(0.75), from: "first", last: false, start: at(1.75), to: "late" },
    { at: at(1.75), from: "second", last: true, start: at(1.75), to: "late" },
    { at: at(0.75), from: "first", last: true, start: at(2.75), to: "started" },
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
    { at: NOW, from: "over", last: true, start: NOW, to: "next" },
  ]);
});

test("only the chain that decides a late finish makes the issue late: back through the need that ends at each start, to a task under way", () => {
  const tasks = [
    timelineTask("a", { runs: [timelineRun("implement", -1, null)] }),
    timelineTask("b", { needs: ["a"] }),
    timelineTask("c", { needs: ["b", "d"] }),
    timelineTask("d"),
    timelineTask("e", { needs: ["a"] }),
  ];
  const planned = new Map([
    ["a", { from: at(0), to: at(1) }],
    ["b", { from: at(1), to: at(3) }],
    ["c", { from: at(3), to: at(6) }],
    ["d", { from: at(0), to: at(2) }],
    ["e", { from: at(1), to: at(5) }],
  ]);
  expect([...lateChain(tasks, planned, at(4), NOW)]).toEqual(["c", "b", "a"]);
  expect([...lateChain(tasks, planned, at(6) + 1, NOW)]).toEqual([]);
  expect([...lateChain(tasks, planned, undefined, NOW)]).toEqual([]);
});

test("a task the limit held up leads the late chain back to the task whose end freed its place", () => {
  const tasks = [
    timelineTask("x", { runs: [timelineRun("implement", -1, null)] }),
    timelineTask("z", { runs: [timelineRun("test", -1, null)] }),
    timelineTask("w", { needs: ["z"] }),
    timelineTask("done", { done_at: hoursFromNow(-3) }),
  ];
  const planned = new Map([
    ["x", { from: at(0), to: at(2) }],
    ["z", { from: at(0), to: at(1) }],
    ["w", { from: at(2), to: at(5) }],
  ]);
  expect([...lateChain(tasks, planned, at(3), NOW)]).toEqual(["w", "x"]);
});

test("the late chain stops at a task that starts now and at a task under way that waits for a place, and takes in no task whose end is that start", () => {
  const tasks = [
    timelineTask("over", { runs: [timelineRun("implement", -3, null)] }),
    timelineTask("last"),
  ];
  const planned = new Map([
    ["over", { from: at(0), to: at(0) }],
    ["last", { from: at(0), to: at(5) }],
  ]);
  expect([...lateChain(tasks, planned, at(2), NOW)]).toEqual(["last"]);
  const quiet = [
    timelineTask("t", { runs: [timelineRun("implement", -1, null)] }),
    timelineTask("q", { runs: [timelineRun("implement", -3, -2)] }),
  ];
  const held = new Map([
    ["t", { from: at(0), to: at(3) }],
    ["q", { from: at(3), to: at(5) }],
  ]);
  expect([...lateChain(quiet, held, at(4), NOW)]).toEqual(["q"]);
});

test("a task that has not started waits for the need that ends last, a need with no bar ending after every other, and counts the rest", () => {
  const tasks = [
    timelineTask("p"),
    timelineTask("q"),
    timelineTask("u", { estimate_minutes: null }),
    timelineTask("done", { done_at: hoursFromNow(-1) }),
    timelineTask("v", { needs: ["p", "q"] }),
    timelineTask("w", { needs: ["q", "u", "p"] }),
    timelineTask("x", { done_at: hoursFromNow(-1), needs: ["p"] }),
    timelineTask("y", { needs: ["p"], runs: [timelineRun("implement", -1, null)] }),
    timelineTask("z", { needs: ["z", "p", "done", "gone", "p"] }),
    timelineTask("after", { needs: ["u"] }),
  ];
  const planned = new Map([
    ["p", { from: at(0), to: at(2) }],
    ["q", { from: at(0), to: at(4) }],
    ["v", { from: at(4), to: at(5) }],
    ["z", { from: at(2), to: at(3) }],
  ]);
  expect(Object.fromEntries(waitsFor(tasks, planned, NOW))).toEqual({
    after: { more: 0, need: "u" },
    v: { more: 1, need: "q" },
    w: { more: 2, need: "u" },
    z: { more: 0, need: "p" },
  });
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

test("a task's agents are its distinct sessions, a run with no session is its agent's, and a run with neither is no agent", () => {
  const task = timelineTask("t1", {
    runs: [
      timelineRun("implement", -3, -2, { session_id: "one" }),
      timelineRun("implement", -2, -1, { session_id: "one" }),
      timelineRun("review", -1, null, { session_id: "two" }),
      timelineRun("merge", null, 0, { agent: "merger", session_id: "" }),
      timelineRun("merge", -0.5, 0, { agent: "merger", session_id: "" }),
      timelineRun("accept", -0.5, 0, { agent: "", session_id: "" }),
      timelineRun("accept", -0.25, 0, { agent: "", session_id: "" }),
    ],
  });
  expect(agentCount(task, NOW)).toBe(3);
});

test("a task that has not started has no agents, though its planning ran in sessions", () => {
  const planning = [
    timelineRun("plan", -3, -2, { session_id: "one" }),
    timelineRun("plan", -2, -1, { session_id: "two" }),
  ];
  expect([
    agentCount(timelineTask("t1", { runs: planning }), NOW),
    agentCount(
      timelineTask("t2", { runs: [...planning, timelineRun("implement", -1, null)] }),
      NOW
    ),
  ]).toEqual([0, 3]);
});

test("the counts of an issue's tasks put each task in one of finished, started and not started, planning and no date counting as not started", () => {
  expect(
    taskCounts(
      [
        timelineTask("a", { done_at: hoursFromNow(-1) }),
        timelineTask("b", { runs: [timelineRun("implement", -1, null)] }),
        timelineTask("c", { runs: [timelineRun("plan", -2, -1)] }),
        timelineTask("d", { estimate_minutes: null, needs: ["d"] }),
        timelineTask("x", { in_plan: false, runs: [timelineRun("review", -1, null)] }),
      ],
      NOW
    )
  ).toEqual({ done: 1, notStarted: 2, underWay: 2 });
  expect(taskCounts([], NOW)).toEqual({ done: 0, notStarted: 0, underWay: 0 });
});

test("a task the limit holds back names the task whose end frees its place, and a task that starts now, has begun or starts at a need's end names none", () => {
  const tasks = [
    timelineTask("x", { runs: [timelineRun("implement", -1, null)] }),
    timelineTask("z", { runs: [timelineRun("test", -1, null)] }),
    timelineTask("w", { needs: ["z"] }),
    timelineTask("v"),
    timelineTask("n"),
    timelineTask("u", { runs: [timelineRun("implement", -3, -2)] }),
    timelineTask("done", { done_at: hoursFromNow(-1) }),
  ];
  const planned = new Map([
    ["x", { from: at(0), to: at(2) }],
    ["z", { from: at(0), to: at(1) }],
    ["w", { from: at(1), to: at(3) }],
    ["v", { from: at(2), to: at(4) }],
    ["n", { from: at(0), to: at(1) }],
    ["u", { from: at(2), to: at(5) }],
    ["done", { from: at(-2), to: at(-1) }],
  ]);
  expect([...freedBy(tasks, planned, NOW)]).toEqual([["v", "x"]]);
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

test("the agents' hours count each agent's open time once, in every role, a run without a session among them", () => {
  const tasks = [
    timelineTask("t1", {
      runs: [
        timelineRun("plan", -4, -3, { session_id: "one" }),
        timelineRun("implement", -3.5, -2, { session_id: "one" }),
        timelineRun("test", -1, null, { session_id: "two" }),
        timelineRun("review", -2, -1, { agent: "reviewer", session_id: "" }),
        timelineRun("review", -1.5, -0.5, { agent: "reviewer", session_id: "" }),
      ],
    }),
  ];
  expect(agentsAtOnce(tasks, at(-4), NOW, NOW).hours).toBe(4.5 * HOUR);
});

test("one agent in two runs at once is one agent, and an open run with no session is at work under its agent's name", () => {
  const tasks = [
    timelineTask("t1", {
      runs: [
        timelineRun("implement", -2, null, { session_id: "one" }),
        timelineRun("test", -1.5, null, { session_id: "one" }),
        timelineRun("review", -1.5, null, { agent: "reviewer", session_id: "" }),
      ],
    }),
  ];
  const agents = agentsAtOnce(tasks, at(-4), NOW, NOW);
  expect([agents.open, agents.most]).toEqual([2, 2]);
  expect(agents.slices.at(-1)?.roles).toEqual(
    new Map([
      ["test", 1],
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
    ].map((task) => taskState(task, NOW))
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

test("All spans from a third of a day before the first time to the last end; a zoom goes back its reach and forward to the last end within 2 weeks, else its reach", () => {
  const all = timeWindow([at(-24)], [at(6)], NOW, "all");
  expect(all.from).toBe(at(-32));
  expect(all.to).toBeCloseTo(at(6) + 38 * HOUR * 0.03);
  const soon = timeWindow([at(-240)], [at(200)], NOW, "four_days");
  expect(soon.from).toBe(NOW - 4 * DAY);
  expect(soon.to).toBeCloseTo(at(200) + (200 * HOUR + 4 * DAY) * 0.03);
  const far = timeWindow([at(-240)], [at(400)], NOW, "four_days");
  expect(far.to).toBeCloseTo(NOW + 4 * DAY + 8 * DAY * 0.03);
  const twoWeeks = timeWindow([at(-400)], [at(14 * 24)], NOW, "two_weeks");
  expect(twoWeeks.to).toBeCloseTo(NOW + 14 * DAY + 28 * DAY * 0.03);
  const past = timeWindow([at(-240)], [at(-5)], NOW, "four_days");
  expect(past.to).toBeCloseTo(NOW + 4 * DAY * 0.03);
});

test("a zoom reaches every held time even where an end more than two weeks away cuts it at its reach", () => {
  const held = timeWindow([at(-240)], [at(500)], NOW, "four_days", [at(9 * 24), at(-30)]);
  expect(held.from).toBe(NOW - 4 * DAY);
  expect(held.to).toBeCloseTo(at(9 * 24) + 13 * DAY * 0.03);
  const near = timeWindow([at(-240)], [at(500)], NOW, "four_days", [at(24)]);
  expect(near.to).toBeCloseTo(NOW + 4 * DAY + 8 * DAY * 0.03);
});

test("hours read in minutes under an hour, tenths under ten hours, and whole hours above", () => {
  expect([45 * 60_000, 7.34 * HOUR, 17.2 * HOUR].map((span) => hoursWords(span))).toEqual([
    "45m",
    "7.3h",
    "17h",
  ]);
  expect([HOUR - 1_000, 59.4 * 60_000].map((span) => hoursWords(span))).toEqual(["1h", "59m"]);
});

test("a task's open needs are its unfinished needs, each once, never itself or a key the read lacks", () => {
  const tasks = [
    timelineTask("a"),
    timelineTask("b", { done_at: hoursFromNow(-1) }),
    timelineTask("c", { needs: ["a", "b", "a", "c", "gone"] }),
  ];
  expect(openNeeds(tasks)).toEqual(
    new Map([
      ["a", []],
      ["b", []],
      ["c", ["a"]],
    ])
  );
});

test("a task under way falls quiet when no step has run for more than a day, planning left out", () => {
  const quiet = (runs: ReturnType<typeof timelineRun>[]) =>
    idleSince(timelineTask("t", { runs }), NOW);
  expect(quiet([timelineRun("implement", -400, -384)])).toBe(at(-384));
  expect(quiet([timelineRun("implement", -400, -384), timelineRun("plan", -30, -29)])).toBe(
    at(-384)
  );
  expect(quiet([timelineRun("implement", -30, -23)])).toBeUndefined();
  expect(quiet([timelineRun("implement", -400, null)])).toBeUndefined();
  expect(quiet([timelineRun("plan", -400, -384)])).toBeUndefined();
  expect(
    idleSince(
      timelineTask("t", { done_at: hoursFromNow(-300), runs: [timelineRun("test", -400, -384)] }),
      NOW
    )
  ).toBeUndefined();
});

test("a task whose runs are all planning has not started", () => {
  expect(
    taskState(
      timelineTask("t", { runs: [timelineRun("plan", -5, -4), timelineRun("plan", -1, null)] }),
      NOW
    )
  ).toBe("not_started");
});

test("a task whose only run starts after the chart's clock has not started, and one whose run starts at the clock has", () => {
  const ahead = timelineTask("a", { runs: [timelineRun("implement", 0.05, null)] });
  const now = timelineTask("n", { runs: [timelineRun("implement", 0, null)] });
  expect([
    taskState(ahead, NOW),
    taskCounts([ahead, now], NOW),
    taskState(ahead, NOW + HOUR),
  ]).toEqual(["not_started", { done: 0, notStarted: 1, underWay: 1 }, "under_way"]);
});

test("only a failed test or review sends a task back", () => {
  expect(
    (["plan", "implement", "test", "review", "accept", "merge"] as const).map((role) =>
      sendsBack(timelineRun(role, -2, -1, { result: "failed" }))
    )
  ).toEqual([false, false, true, true, false, false]);
});

test("every open need with an end sends one arrow, and only the need that ends last is marked last", () => {
  const tasks = [
    timelineTask("a", { runs: [timelineRun("implement", -1, null)] }),
    timelineTask("b", { estimate_minutes: 180 }),
    timelineTask("c", { estimate_minutes: 0 }),
    timelineTask("d", { done_at: hoursFromNow(-2) }),
    timelineTask("e", { estimate_minutes: null }),
    timelineTask("f", { needs: ["a", "b", "d", "e", "a"] }),
    timelineTask("g", { needs: ["a", "b"] }),
  ];
  const planned = new Map([
    ["a", { from: at(0), to: at(1) }],
    ["b", { from: at(0), to: at(3) }],
    ["f", { from: at(3), to: at(4) }],
    ["g", { from: at(3), to: at(4) }],
  ]);
  expect(
    needArrows(tasks, planned).map(
      (arrow) => `${arrow.from}>${arrow.to}${arrow.last ? " last" : ""}`
    )
  ).toEqual(["a>f", "b>f last", "a>g", "b>g last"]);
});

test("more than five never-started tasks with no estimate in a row fold into one, planning runs counting as not started, and five or fewer stay", () => {
  const idle = (key: string, extra = {}) => timelineTask(key, { estimate_minutes: null, ...extra });
  const rows = foldRuns(
    [
      timelineTask("a"),
      ...["b", "c", "d", "e", "f"].map((key) => idle(key)),
      idle("g", { runs: [timelineRun("plan", -2, -1)] }),
      timelineTask("h"),
      ...["i", "j", "k", "l", "m"].map((key) => idle(key)),
    ],
    NOW
  );
  expect(rows.map((row) => ("tasks" in row ? `${row.key}:${row.tasks.length}` : row.key))).toEqual([
    "a",
    "+b:6",
    "h",
    "i",
    "j",
    "k",
    "l",
    "m",
  ]);
});

test("a fold stands just after the last row with work, folds keeping their order, and stays where it stands when no row with work comes after it", () => {
  const idle = (key: string) => timelineTask(key, { estimate_minutes: null });
  const six = (first: string) =>
    Array.from({ length: 6 }, (_unused, index) => idle(`${first}${index}`));
  const worked = (key: string) => timelineTask(key, { runs: [timelineRun("implement", -2, -1)] });
  const keysOf = (rows: ReturnType<typeof foldRuns>) =>
    rows.map((row) => ("tasks" in row ? `${row.key}:${row.tasks.length}` : row.key));
  expect(
    keysOf(
      foldRuns(
        [
          worked("a"),
          ...six("b"),
          worked("c"),
          ...six("d"),
          timelineTask("e", { done_at: hoursFromNow(-1) }),
          timelineTask("f"),
        ],
        NOW
      )
    )
  ).toEqual(["a", "c", "e", "+b0:6", "+d0:6", "f"]);
  expect(keysOf(foldRuns([worked("a"), ...six("b"), timelineTask("c")], NOW))).toEqual([
    "a",
    "+b0:6",
    "c",
  ]);
});

test("outputs turn into columns only when more than twenty of them would touch, each column counting what merged, opened and was written in its stretch", () => {
  const room = 1000;
  const touching = (count: number) =>
    Array.from({ length: count }, (_unused, index) =>
      timelineDocument(`d${index}.md`, -10 + index * 0.01)
    );
  expect(outputColumns(touching(20), at(-20), at(0), room)).toBeUndefined();
  const columns = outputColumns(
    [
      ...touching(21),
      pullRequest(1, {
        merged_at: hoursFromNow(-10),
        opened_at: hoursFromNow(-12),
        state: "merged",
      }),
    ],
    at(-20),
    at(0),
    room
  );
  expect(columns?.reduce((sum, column) => sum + column.documents, 0)).toBe(21);
  expect(columns?.reduce((sum, column) => sum + column.merged, 0)).toBe(1);
  expect(columns?.reduce((sum, column) => sum + column.opened, 0)).toBe(1);
  const spread = Array.from({ length: 30 }, (_unused, index) =>
    timelineDocument(`s${index}.md`, -19 + index * 0.6)
  );
  expect(outputColumns(spread, at(-20), at(0), room)).toBeUndefined();
  expect(outputColumns(touching(30), at(-20), at(0), 0)).toBeUndefined();
});

test("a child task is named by its issue and key, its needs in its own issue and to the parent issue turn into the same names, and a child issue closed as done finishes it then", () => {
  const read = {
    issue_key: "ROOT-1",
    tasks: [
      timelineTask("a", { needs: ["CHILD-2/b"] }),
      childTask("CHILD-2", "b", { needs: ["c", "ROOT-1/a", "OTHER-3/d"] }),
      childTask("CHILD-2", "c", { issue_closed_at: hoursFromNow(-5), issue_status: "done" }),
    ],
  };
  const tasks = timelineTasks(read);
  expect(read.tasks.map(timelineTaskId)).toEqual(["a", "CHILD-2/b", "CHILD-2/c"]);
  expect(tasks.map((task) => [task.key, task.needs])).toEqual([
    ["a", ["CHILD-2/b"]],
    ["CHILD-2/b", ["CHILD-2/c", "a", "OTHER-3/d"]],
    ["CHILD-2/c", []],
  ]);
  expect(tasks.map((task) => [isDone(task), task.done_at])).toEqual([
    [false, null],
    [false, null],
    [true, hoursFromNow(-5)],
  ]);
});

test("a child task resolves a same-issue dependency with a claim key", () => {
  const tasks = timelineTasks({
    issue_key: "ROOT-1",
    tasks: [
      childTask("CHILD-2", "document", { needs: ["claim/shared"] }),
      childTask("CHILD-2", "claim/shared"),
      timelineTask("root", { needs: ["CHILD-2/claim/shared"] }),
    ],
  });
  expect(tasks.map(({ key, needs }) => [key, needs])).toEqual([
    ["CHILD-2/document", ["CHILD-2/claim/shared"]],
    ["CHILD-2/claim/shared", []],
    ["root", ["CHILD-2/claim/shared"]],
  ]);
});

test("a task is finished by its done flag where the read has one, with no time too, and by its done time where it has none", () => {
  expect(
    [
      timelineTask("a", { done: true }),
      timelineTask("b", { done: false, done_at: hoursFromNow(-1) }),
      timelineTask("c", { done_at: hoursFromNow(-1) }),
      timelineTask("d"),
    ].map((task) => [isDone(task), taskState(task, NOW)])
  ).toEqual([
    [true, "done"],
    [false, "not_started"],
    [true, "done"],
    [false, "not_started"],
  ]);
  const planned = forecasts(
    [timelineTask("a", { done: true }), timelineTask("b", { estimate_minutes: 60, needs: ["a"] })],
    NOW
  );
  expect([planned.has("a"), planned.get("b")]).toEqual([false, { from: NOW, to: at(1) }]);
});

test("a retrospective run is not in the hours used: an implement run of 2 hours and a retrospective of 1 hour use 2 hours", () => {
  const task = timelineTask("t1", {
    done_at: hoursFromNow(-1),
    runs: [
      timelineRun("implement", -4, -2),
      timelineRun("review", -2, -1, { retrospective: true, session_id: "retro" }),
    ],
  });
  expect(hoursUsed(task, NOW)).toBe(2 * HOUR);
});

test("a task that waits for an open child task has no forecast and names it, one that waits for a child closed as done starts when it closed, and a child task gets no forecast, and the finish counts the one with no forecast as having no date", () => {
  const tasks = timelineTasks({
    issue_key: "ROOT-1",
    tasks: [
      timelineTask("t", { needs: ["CHILD-2/open"] }),
      timelineTask("u", { needs: ["CHILD-2/closed"] }),
      childTask("CHILD-2", "open"),
      childTask("CHILD-2", "closed", { issue_closed_at: hoursFromNow(-3), issue_status: "done" }),
    ],
  });
  const planned = forecasts(tasks, NOW);
  expect([...planned.keys()]).toEqual(["u"]);
  expect(planned.get("u")).toEqual({ from: NOW, to: at(1) });
  expect([...undatedTasks(tasks)]).toEqual([["t", { cause: "CHILD-2/open", kind: "child" }]]);
  expect(finishOf(tasks, planned, undefined, NOW)).toMatchObject({
    at: at(1),
    undated: 1,
    unestimated: 0,
  });
});

test("forecasts, the late chain, arrows and what waits end on a circle across issues and on a task that needs itself, and the finish counts both as having no date", () => {
  const tasks = timelineTasks({
    issue_key: "PARENT-1",
    tasks: [
      timelineTask("a", { needs: ["CHILD-2/b"] }),
      childTask("CHILD-2", "b", { needs: ["PARENT-1/a"] }),
      timelineTask("s", { needs: ["s"] }),
      timelineTask("r", { estimate_minutes: 120, runs: [timelineRun("implement", -1, null)] }),
    ],
  });
  const planned = forecasts(tasks, NOW);
  expect([...planned.keys()]).toEqual(["r"]);
  expect([...lateChain(tasks, planned, at(0.5), NOW)]).toEqual(["r"]);
  expect(needArrows(tasks, planned)).toEqual([]);
  expect([...waitsFor(tasks, planned, NOW).keys()]).toEqual(["a"]);
  expect([...waitingOn(tasks)]).toEqual([
    ["CHILD-2/b", 1],
    ["a", 1],
  ]);
  expect([...undatedTasks(tasks)]).toEqual([
    ["a", { kind: "circle", next: "CHILD-2/b" }],
    ["s", { kind: "itself" }],
  ]);
  expect(finishOf(tasks, planned, undefined, NOW)).toMatchObject({ undated: 2, unestimated: 0 });
});

test("the finish counts a task in a circle with no estimate only as having no estimate, and one with an estimate as having no date", () => {
  const tasks = [
    timelineTask("a", { estimate_minutes: null, needs: ["b"] }),
    timelineTask("b", { needs: ["a"] }),
    timelineTask("r", { runs: [timelineRun("implement", -1, null)] }),
  ];
  expect(finishOf(tasks, forecasts(tasks, NOW), undefined, NOW)).toMatchObject({
    undated: 1,
    unestimated: 1,
  });
});

test("child tasks count toward none of the own task counts", () => {
  const tasks = timelineTasks({
    issue_key: "ROOT-1",
    tasks: [
      timelineTask("a", { runs: [timelineRun("implement", -2, -1)] }),
      timelineTask("b"),
      childTask("CHILD-2", "c0"),
      childTask("CHILD-4", "c0", { issue_closed_at: hoursFromNow(-1), issue_status: "done" }),
    ],
  });
  expect(taskCounts(tasks, NOW)).toEqual({ done: 0, notStarted: 1, underWay: 1 });
});

test("the finish runs the same forecast with the quartile ratios, with the same tasks at once, for its early and late ends", () => {
  const ratio = { median: 1, project: "CORE", q25: 0.5, q75: 2, tasks: 18 };
  const tasks = [
    timelineTask("a", { estimate_minutes: 10 * 60 }),
    timelineTask("b", { estimate_minutes: 10 * 60 }),
    timelineTask("c", { estimate_minutes: null }),
  ];
  const finish = (with_: typeof ratio | null, due?: number) =>
    finishOf(tasks, forecasts(tasks, NOW, with_), due, NOW, with_);
  expect(finish(ratio)).toEqual({
    at: at(20),
    early: at(10),
    last: at(40),
    lateness: undefined,
    sooner: false,
    undated: 0,
    unestimated: 1,
  });
  expect(finish(ratio, at(30))?.lateness).toBe("may_be_late");
  expect(finish(ratio, at(9))?.lateness).toBe("late");
  expect(finish(ratio, at(40))?.lateness).toBe("may_be_late");
  expect(finish(ratio, at(40) + 1)?.lateness).toBe("in_time");
  expect(finish(null, at(19))).toMatchObject({
    at: at(20),
    early: at(20),
    last: at(20),
    lateness: "late",
  });
  expect(finish(null, at(20))?.lateness).toBe("late");
  expect(finish(null, at(20) + 1)?.lateness).toBe("in_time");
  expect(finishOf([], new Map(), undefined, NOW, ratio)).toBeUndefined();
});

test("the finish of a part of the tasks takes its ends from the forecast of all of them: a task that waits for another ends where that forecast ends it", () => {
  const ratio = { median: 1, project: "CORE", q25: 0.5, q75: 2, tasks: 18 };
  const a = timelineTask("a", { estimate_minutes: 10 * 60 });
  const b = timelineTask("b", { estimate_minutes: 10 * 60, needs: ["a"] });
  const c = timelineTask("c", { estimate_minutes: null });
  const d = timelineTask("d", { estimate_minutes: 60, needs: ["d"] });
  const tasks = [a, b, c, d];
  const planned = forecasts(tasks, NOW, ratio);
  const part = (of: readonly TimelineTask[], due?: number) =>
    finishOf(tasks, planned, due, NOW, ratio, false, of);
  expect(part([b])).toEqual({
    at: at(20),
    early: at(10),
    last: at(40),
    lateness: undefined,
    sooner: false,
    undated: 0,
    unestimated: 0,
  });
  expect(part([a])).toEqual({
    at: at(10),
    early: at(5),
    last: at(20),
    lateness: undefined,
    sooner: false,
    undated: 0,
    unestimated: 0,
  });
  expect(part([b, c, d], at(30))).toEqual({
    at: at(20),
    early: at(10),
    last: at(40),
    lateness: "may_be_late",
    sooner: false,
    undated: 1,
    unestimated: 1,
  });
  expect(part([c])).toBeUndefined();
  expect(part([])).toBeUndefined();
});

test("an issue is late once the early end reaches the due date's end, may be late when that end falls inside the range, and in time when the late end comes before it", () => {
  expect(latenessOf(at(10), at(40), undefined)).toBeUndefined();
  expect(latenessOf(at(10), at(40), at(10) + 1)).toBe("may_be_late");
  expect(latenessOf(at(10), at(40), at(10))).toBe("late");
  expect(latenessOf(at(10), at(40), at(40) + 1)).toBe("in_time");
  expect(latenessOf(at(10), at(10), at(10) + 1)).toBe("in_time");
  expect(latenessOf(at(10), at(10), at(10))).toBe("late");
});

test("a running task with no estimate keeps its slot: one at a time leaves the waiting task no forecast and the issue no finish, and with two at once it starts now in the other", () => {
  const running = timelineTask("t1", {
    estimate_minutes: null,
    runs: [timelineRun("implement", -2, null)],
  });
  const waiting = timelineTask("t2", { estimate_minutes: 60 });
  const alone = [running, waiting];
  expect(Object.fromEntries(forecasts(alone, NOW))).toEqual({});
  expect(finishOf(alone, forecasts(alone, NOW), undefined, NOW)).toBeUndefined();
  const together = [
    ...alone,
    timelineTask("t3", { done_at: hoursFromNow(-8), runs: [timelineRun("implement", -10, -8)] }),
    timelineTask("t4", { done_at: hoursFromNow(-8), runs: [timelineRun("test", -10, -8)] }),
  ];
  expect(Object.fromEntries(forecasts(together, NOW))).toEqual({ t2: { from: NOW, to: at(1) } });
});

test("a due date ends where the next day starts, and an end at that instant falls on the next day: late when the early end reaches it, may be late when only the late end does", () => {
  const due = at(24);
  expect(latenessOf(due, due, due)).toBe("late");
  expect(latenessOf(due - 1, due, due)).toBe("may_be_late");
  expect(latenessOf(due - 1, due - 1, due)).toBe("in_time");
  const tasks = [timelineTask("a", { runs: [timelineRun("implement", -1, null)] })];
  expect([...lateChain(tasks, new Map([["a", { from: at(0), to: due }]]), due, NOW)]).toEqual([
    "a",
  ]);
  expect([...lateChain(tasks, new Map([["a", { from: at(0), to: due - 1 }]]), due, NOW)]).toEqual(
    []
  );
});

test("hours words round to the nearest, or down when they follow at least", () => {
  const spans = [700_000, 9.99 * HOUR, (11 + 2 / 3) * HOUR];
  const words = (down: boolean) => spans.map((span) => hoursWords(span, down));
  expect(words(false)).toEqual(["12m", "10h", "12h"]);
  expect(words(true)).toEqual(["11m", "9.9h", "11h"]);
});

function sessionOf(run: TimelineRun): string | undefined {
  return run.session_id || run.agent || undefined;
}

function referenceAgentsAtOnce(
  tasks: readonly TimelineTask[],
  from: number,
  to: number,
  now: number
): AgentsAtOnce {
  const spans = tasks.flatMap((task) =>
    task.runs.flatMap((run) => {
      const span = runSpan(run, now);
      const session = sessionOf(run);
      return span === undefined || session === undefined || span.to <= span.from
        ? []
        : [{ role: run.role, session, span }];
    })
  );
  const points = [...new Set(spans.flatMap(({ span }) => [span.from, span.to]))].sort(
    (a, b) => a - b
  );
  const moments = points.slice(0, -1).map((start, index) => {
    const end = points[index + 1] ?? start;
    const bySession = new Map<string, { role: TimelineRun["role"]; start: number }>();
    for (const { role, session, span } of spans) {
      if (span.from > start || span.to < end) continue;
      const held = bySession.get(session);
      if (held === undefined || span.from > held.start)
        bySession.set(session, { role, start: span.from });
    }
    const roles = new Map<TimelineRun["role"], number>();
    for (const { role } of bySession.values()) roles.set(role, (roles.get(role) ?? 0) + 1);
    return { from: start, roles, to: end, total: bySession.size };
  });
  const open = new Set(
    tasks.flatMap((task) =>
      task.runs.flatMap((run) =>
        runOpen(run) && (instant(run.started_at) ?? now) <= now ? (sessionOf(run) ?? []) : []
      )
    )
  ).size;
  const most = moments.reduce((highest, moment) => Math.max(highest, moment.total), open);
  const bySession = new Map<string, { from: number; to: number }[]>();
  for (const run of tasks.flatMap((task) => task.runs)) {
    const span = runSpan(run, now);
    const session = sessionOf(run);
    if (span !== undefined && session !== undefined)
      bySession.set(session, [...(bySession.get(session) ?? []), span]);
  }
  let hours = 0;
  for (const held of bySession.values()) {
    let reached = Number.NEGATIVE_INFINITY;
    for (const span of [...held].sort((one, other) => one.from - other.from)) {
      if (span.to <= reached) continue;
      hours += span.to - Math.max(span.from, reached);
      reached = span.to;
    }
  }
  if (to <= from) return { hours, most, open, slices: [] };
  const count = Math.min(160, Math.ceil((to - from) / (30 * MINUTE)));
  const width = (to - from) / count;
  const slices = Array.from({ length: count }, (_unused, index) => {
    const start = from + index * width;
    const end = start + width;
    const highest = moments.reduce<(typeof moments)[number] | undefined>(
      (held, moment) =>
        Math.min(end, moment.to) > Math.max(start, moment.from) && moment.total > (held?.total ?? 0)
          ? moment
          : held,
      undefined
    );
    return { from: start, roles: highest?.roles ?? new Map(), to: end, total: highest?.total ?? 0 };
  });
  return { hours, most, open, slices };
}

function plainAgents(agents: AgentsAtOnce) {
  return {
    ...agents,
    slices: agents.slices.map((slice) => ({
      ...slice,
      roles: [...slice.roles.entries()].sort(([one], [other]) => one.localeCompare(other)),
    })),
  };
}

test("the agents at once give what the count of every moment against every run gave, on many runs with shared starts, ends and sessions", () => {
  let seed = 7;
  const random = (count: number) => {
    seed = (seed * 1_103_515_245 + 12_345) % 2_147_483_648;
    return Math.floor((seed / 2_147_483_648) * count);
  };
  const roles = ["plan", "implement", "test", "review", "merge", "accept"] as const;
  const quarter = (hours: number) => Math.round(hours * 4) / 4;
  for (let round = 0; round < 300; round += 1) {
    const tasks = Array.from({ length: 1 + random(5) }, (_task, key) =>
      timelineTask(`t${key}`, {
        runs: Array.from({ length: random(12) }, () => {
          const from = quarter(-48 + random(200) / 4);
          const kind = random(6);
          const to = kind === 0 ? null : quarter(from + random(40) / 4 - 1);
          return timelineRun(
            roles[random(roles.length)] ?? "implement",
            kind === 1 ? 1 : from,
            to,
            {
              agent: random(4) === 0 ? `agent-${random(3)}` : "",
              result: kind === 2 ? "passed" : to === null ? null : "passed",
              session_id: random(5) === 0 ? "" : `s${random(4)}`,
              ...(kind === 3 ? { started_at: null } : {}),
            }
          );
        }),
      })
    );
    const from = at(-50 + random(60));
    const to = random(8) === 0 ? from : at(-10 + random(12));
    expect(plainAgents(agentsAtOnce(tasks, from, to, NOW))).toEqual(
      plainAgents(referenceAgentsAtOnce(tasks, from, to, NOW))
    );
  }
});

test("a task with a bar whose need names a key no row has draws no arrow, though the plan holds a bar for that key, and plans as if the need were absent", () => {
  const waiting = timelineTask("b", { needs: ["gone"] });
  const planned = forecasts([waiting], NOW);
  expect(planned).toEqual(forecasts([timelineTask("b")], NOW));
  expect(planned.get("b")).toEqual({ from: NOW, to: at(1) });
  const wider = new Map(planned);
  wider.set("gone", { from: at(-2), to: at(-1) });
  expect(needArrows([waiting], wider)).toEqual([]);
  expect(needArrows([waiting, timelineTask("gone")], wider)).toEqual([
    { at: at(-1), from: "gone", last: true, start: NOW, to: "b" },
  ]);
});

test("while a run the forecast counts has a result and no end, the finish may come sooner, has no range, and may be late only when its own day is past the due day", () => {
  const ratio = { median: 1, project: "CORE", q25: 0.5, q75: 2, tasks: 18 };
  const finish = (last: TimelineRun, due: number, with_: typeof ratio | null = null) => {
    const tasks = [
      timelineTask("a", {
        estimate_minutes: 10 * 60,
        runs: [timelineRun("implement", -10, -9), last],
      }),
    ];
    return finishOf(tasks, forecasts(tasks, NOW, with_), due, NOW, with_);
  };
  const unended = timelineRun("test", -8, null, { result: "passed" });
  expect(finish(unended, at(5))).toEqual({
    at: at(9),
    early: at(9),
    last: at(9),
    lateness: "may_be_late",
    sooner: true,
    undated: 0,
    unestimated: 0,
  });
  expect(finish(unended, at(9) + 1)?.lateness).toBe("in_time");
  expect(finish(unended, NOW)?.lateness).toBe("may_be_late");
  expect(finish(unended, at(12), ratio)).toMatchObject({ last: at(9), lateness: "in_time" });
  expect(finish(timelineRun("test", -8, -1), at(5))).toMatchObject({
    at: at(2),
    lateness: "in_time",
    sooner: false,
  });
  expect(finish(timelineRun("plan", -8, null, { result: "passed" }), at(5))).toMatchObject({
    early: at(9),
    lateness: "late",
    sooner: false,
  });
});

test("a run with a result and no end makes the finish sooner wherever the forecast counts it: in the tasks at once too, for a task done or not, a retrospective run, or a task of an issue under it", () => {
  const rest = [
    timelineTask("y", { done_at: hoursFromNow(-2), runs: [timelineRun("implement", -4, -2)] }),
    timelineTask("a", { estimate_minutes: 180 }),
    timelineTask("b", { estimate_minutes: 180 }),
  ];
  const finish = (beside: TimelineTask) => {
    const tasks = [...rest, beside];
    return finishOf(tasks, forecasts(tasks, NOW), at(5), NOW);
  };
  const run = (to: number | null, extra: Partial<TimelineRun> = {}) =>
    timelineRun("test", -3, to, { result: "passed", ...extra });
  const unestimated = (last: TimelineRun, extra: Partial<TimelineTask> = {}) =>
    timelineTask("x", { estimate_minutes: null, runs: [last], ...extra });
  expect(finish(unestimated(run(-2)))).toMatchObject({
    at: at(3),
    lateness: "in_time",
    sooner: false,
  });
  for (const beside of [
    unestimated(run(null)),
    unestimated(run(null), { done_at: hoursFromNow(-1) }),
    unestimated(run(null, { retrospective: true })),
    childTask("A-1", "x", { runs: [run(null)] }),
  ]) {
    expect(finish(beside)).toMatchObject({
      at: at(6),
      early: at(6),
      last: at(6),
      lateness: "may_be_late",
      sooner: true,
    });
  }
  expect(finish(unestimated(run(null, { role: "plan" })))).toMatchObject({
    at: at(6),
    lateness: "late",
    sooner: false,
  });
});

test("the issue's finish is a finish, or why it has none: tasks or issues under it left out of the read, or running tasks with no date holding every place", () => {
  const read = (tasks: number, children: number) => ({
    omitted_child_issues: children,
    omitted_tasks: tasks,
  });
  const one = [timelineTask("a", { estimate_minutes: 120 })];
  const finish = (left: ReturnType<typeof read>, tasks = one) =>
    issueFinish(left, { leftOut: false, tasks }, forecasts(tasks, NOW), undefined, NOW);
  expect(finish(read(0, 0))).toMatchObject({ at: at(2) });
  expect(finish(read(3, 0))).toEqual({ children: 0, reason: "left_out", tasks: 3 });
  expect(finish(read(0, 1))).toEqual({ children: 1, reason: "left_out", tasks: 0 });
  const held = [
    timelineTask("r", { estimate_minutes: null, runs: [timelineRun("implement", -1, null)] }),
    timelineTask("w"),
  ];
  expect(finish(read(0, 0), held)).toEqual({ holders: 1, reason: "held" });
  expect(finish(read(0, 0), [])).toBeUndefined();
});

test("with milestones, the issue's finish is the latest expected time of those not done; where one not done has none, there is no finish and the reason counts them", () => {
  const tasks = [timelineTask("a", { estimate_minutes: 60 })];
  const planned = forecasts(tasks, NOW);
  const read = { omitted_child_issues: 0, omitted_tasks: 0 };
  expect(
    issueFinish(read, { leftOut: false, tasks }, planned, at(30), NOW, null, [
      { done: false, expectedAt: at(20) },
      { done: false, expectedAt: at(40) },
      { done: true, expectedAt: undefined },
    ])
  ).toEqual({
    at: at(40),
    early: at(40),
    last: at(40),
    lateness: "late",
    milestones: true,
    sooner: false,
    undated: 0,
    unestimated: 0,
  });
  expect(
    issueFinish(read, { leftOut: false, tasks }, planned, undefined, NOW, null, [
      { done: false, expectedAt: at(20) },
      { done: false, expectedAt: undefined },
      { done: false, expectedAt: undefined },
    ])
  ).toEqual({ count: 2, reason: "milestone" });
  expect(
    issueFinish(read, { leftOut: false, tasks }, planned, undefined, NOW, null, [
      { done: true, expectedAt: undefined },
    ])
  ).toMatchObject({ at: at(1) });
  expect(
    issueFinish(
      { omitted_child_issues: 0, omitted_tasks: 3 },
      { leftOut: false, tasks },
      planned,
      undefined,
      NOW,
      null,
      [{ done: false, expectedAt: at(20) }]
    )
  ).toMatchObject({ at: at(20), milestones: true });
});

test("the one list of counted runs holds the tasks, those under it without runs, a task for each run of a child's list and for each folded span, and says where the read left runs out", () => {
  const read = timelineRead(
    [
      timelineTask("a", { runs: [timelineRun("implement", -3, -2)] }),
      childTask("A-1", "c", { runs: [timelineRun("test", -5, -4)] }),
    ],
    {
      child_issues: [
        childIssue("A-1", "in_progress", { runs: [timelineRun("review", -2, null)] }),
        childIssue("A-2", "done", { closed_at: hoursFromNow(-1) }),
      ],
      folded_agent_spans: [{ from: hoursFromNow(-6), role: "test", to: null }],
    }
  );
  const counted = countedRuns(read);
  expect(
    counted.tasks.map((task) => [
      task.key,
      task.issue_key,
      task.runs.map((run) => run.role),
      isDone(task),
    ])
  ).toEqual([
    ["a", undefined, ["implement"], false],
    ["A-1/c", "A-1", [], false],
    ["#A-1 0", "A-1", ["review"], false],
    ["+folded 0", "+folded", ["test"], true],
  ]);
  expect(counted.leftOut).toBe(false);
  expect(mostAtOnce(counted.tasks, NOW)).toBe(2);
  expect(slotHolders(counted.tasks, NOW).map((task) => task.key)).toEqual(["#A-1 0"]);
  const child = read.child_issues[0];
  if (child === undefined) throw new Error("the read has no child");
  expect([
    countedRuns({ ...read, omitted_folded_agent_spans: 1 }).leftOut,
    countedRuns({ ...read, child_issues: [{ ...child, omitted_runs: 1 }] }).leftOut,
    countedRuns({ ...read, folded_agent_spans: null }).leftOut,
    countedRuns({ ...read, child_issues: [], folded_agent_spans: null }).leftOut,
  ]).toEqual([true, true, true, false]);
});

test("a claim plan's task is under way as the server records it, with no run, and not started or done likewise", () => {
  const claimed = (state: "not_started" | "under_way" | "done" | "dropped", done = false) =>
    timelineTask(`claim/${state}`, {
      claim: { started_at: hoursFromNow(-1), state, steps: [], task_id: state },
      done,
      done_at: done ? hoursFromNow(-1) : null,
      task_state_known: true,
    });
  expect(
    [claimed("not_started"), claimed("under_way"), claimed("done", true), claimed("dropped")].map(
      (task) => taskState(task, NOW)
    )
  ).toEqual(["not_started", "under_way", "done", "not_started"]);
});
