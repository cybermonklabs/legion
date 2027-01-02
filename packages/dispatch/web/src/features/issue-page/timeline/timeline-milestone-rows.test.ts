import { expect, test } from "bun:test";
import type { MilestoneRead, TimelineTask } from "@legion/contracts/dispatch-api-v2";

import { HOUR, wallClock } from "../plan-filter/gantt-time";
import { forecasts } from "./timeline-arithmetic";
import { hoursFromNow, TIMELINE_NOW as NOW, timelineRun, timelineTask } from "./timeline-fixture";
import {
  firstOpenMilestone,
  milestoneArrows,
  milestoneItems,
  outsideMilestones,
} from "./timeline-milestone-rows";

const UTC = wallClock("UTC");
const at = (hours: number): number => NOW + hours * HOUR;

function milestone(
  id: string,
  order: number,
  tasks: readonly string[],
  extra: Partial<MilestoneRead> = {}
) {
  return {
    done_at: null,
    due_date: null,
    due_date_by: null,
    due_date_set_at: null,
    id,
    missing_tasks: [],
    name: id,
    order,
    tasks: [...tasks],
    updated_at: new Date(NOW).toISOString(),
    updated_by: { id: "architect", kind: "session" },
    ...extra,
  } as MilestoneRead;
}

function itemsOf(tasks: readonly TimelineTask[], milestones: readonly MilestoneRead[]) {
  const planned = forecasts(tasks, NOW);
  return milestoneItems(milestones, tasks, tasks, planned, NOW, UTC, null);
}

test("finished milestones come first in their order, then the others in theirs", () => {
  const tasks = [
    timelineTask("a", { estimate_minutes: 60 }),
    timelineTask("b", { done_at: hoursFromNow(-2), runs: [timelineRun("implement", -4, -2)] }),
    timelineTask("c", { done_at: hoursFromNow(-1), runs: [timelineRun("implement", -3, -1)] }),
  ];
  const items = itemsOf(tasks, [
    milestone("open", 0, ["a"]),
    milestone("marked", 2, ["c"], { done_at: hoursFromNow(-1) }),
    milestone("finished", 1, ["b"]),
  ]);
  expect(items.map((item) => item.milestone.id)).toEqual(["finished", "marked", "open"]);
  expect(outsideMilestones(tasks, items)).toEqual([]);
});

test("the milestone open at first is the first unfinished one with a started task", () => {
  const tasks = [
    timelineTask("a", { estimate_minutes: 60 }),
    timelineTask("b", { estimate_minutes: 60, runs: [timelineRun("implement", -1, null)] }),
    timelineTask("c", { estimate_minutes: 60, runs: [timelineRun("implement", -2, null)] }),
    timelineTask("d", { done_at: hoursFromNow(-1), runs: [timelineRun("implement", -3, -1)] }),
  ];
  const items = itemsOf(tasks, [
    milestone("waiting", 0, ["a"]),
    milestone("started", 1, ["b"]),
    milestone("later", 2, ["c"]),
    milestone("finished", 3, ["d"]),
  ]);
  expect(firstOpenMilestone(items, NOW)).toBe("milestone:started");
  expect(firstOpenMilestone(itemsOf(tasks, [milestone("waiting", 0, ["a"])]), NOW)).toBeUndefined();
});

test("a milestone's bar is worked from its first run to now, or to the day it was marked done, then expected up to its finish; one not started is expected from its first forecast start", () => {
  const a = timelineTask("a", {
    estimate_minutes: 10 * 60,
    runs: [timelineRun("plan", -9, -8), timelineRun("implement", -6, null)],
  });
  const b = timelineTask("b", { estimate_minutes: 2 * 60, needs: ["a"] });
  const c = timelineTask("c", {
    done_at: hoursFromNow(-3),
    runs: [timelineRun("implement", -5, -3)],
  });
  const [done, started, waiting] = itemsOf(
    [a, b, c],
    [
      milestone("started", 1, ["a"]),
      milestone("waiting", 2, ["b"]),
      milestone("done", 0, ["c"], { done_at: hoursFromNow(-2) }),
    ]
  );
  expect(started?.spans).toEqual({
    expected: { from: NOW, to: at(4) },
    worked: { from: at(-6), to: NOW },
  });
  expect(waiting?.spans).toEqual({ expected: { from: at(4), to: at(6) }, worked: undefined });
  expect(done?.spans).toEqual({ expected: undefined, worked: { from: at(-5), to: at(-2) } });
});

test("one arrow joins two milestones where a task of one waits for an unfinished task of the other, from the end of the first bar to the start of the second", () => {
  const tasks = [
    timelineTask("a1", { estimate_minutes: 60 }),
    timelineTask("a2", { estimate_minutes: 60 }),
    timelineTask("b1", { estimate_minutes: 60, needs: ["a1", "a2"] }),
    timelineTask("b2", { estimate_minutes: 60, needs: ["a1"] }),
    timelineTask("d", { done_at: hoursFromNow(-1), runs: [timelineRun("implement", -2, -1)] }),
    timelineTask("c1", { estimate_minutes: 60, needs: ["d"] }),
  ];
  const items = itemsOf(tasks, [
    milestone("A", 0, ["a1", "a2"]),
    milestone("B", 1, ["b1", "b2"]),
    milestone("D", 2, ["d"]),
    milestone("C", 3, ["c1"]),
  ]);
  const byId = new Map(items.map((item) => [item.milestone.id, item]));
  expect(milestoneArrows(items)).toEqual([
    {
      from: "milestone:A",
      fromAt: byId.get("A")?.spans.expected?.to ?? Number.NaN,
      rest: true,
      to: "milestone:B",
      toAt: byId.get("B")?.spans.expected?.from ?? Number.NaN,
    },
  ]);
});

test("no arrow joins two milestones where the waiting one has started or where tasks wait both ways, and each milestone keeps the names of the ones it waits for", () => {
  const tasks = [
    timelineTask("a1", { estimate_minutes: 60 }),
    timelineTask("b1", { estimate_minutes: 60, runs: [timelineRun("implement", -1, null)] }),
    timelineTask("b2", { estimate_minutes: 60, needs: ["a1"] }),
    timelineTask("c1", { estimate_minutes: 60 }),
    timelineTask("c2", { estimate_minutes: 60, needs: ["d1"] }),
    timelineTask("d1", { estimate_minutes: 60 }),
    timelineTask("d2", { estimate_minutes: 60, needs: ["c1"] }),
    timelineTask("e1", { estimate_minutes: 60 }),
    timelineTask("f1", { estimate_minutes: 60, needs: ["e1"] }),
  ];
  const items = itemsOf(tasks, [
    milestone("A", 0, ["a1"]),
    milestone("B", 1, ["b1", "b2"]),
    milestone("C", 2, ["c1", "c2"]),
    milestone("D", 3, ["d1", "d2"]),
    milestone("E", 4, ["e1"]),
    milestone("F", 5, ["f1"]),
  ]);
  expect(milestoneArrows(items).map((arrow) => `${arrow.from} ${arrow.to}`)).toEqual([
    "milestone:E milestone:F",
  ]);
  expect(Object.fromEntries(items.map((item) => [item.milestone.id, item.waitsFor]))).toEqual({
    A: [],
    B: ["A"],
    C: ["D"],
    D: ["C"],
    E: [],
    F: ["E"],
  });
});

test("a milestone's sign is a task's: done when it is marked done or every task is finished, under way when a task has started or finished, else not started", () => {
  const tasks = [
    timelineTask("a", { estimate_minutes: 60 }),
    timelineTask("b", { estimate_minutes: 60, runs: [timelineRun("implement", -1, null)] }),
    timelineTask("c", { done_at: hoursFromNow(-1), runs: [timelineRun("implement", -2, -1)] }),
    timelineTask("d", { done_at: hoursFromNow(-1), runs: [timelineRun("implement", -2, -1)] }),
    timelineTask("e", { estimate_minutes: 60 }),
  ];
  const items = itemsOf(tasks, [
    milestone("waiting", 0, ["a"]),
    milestone("started", 1, ["b"]),
    milestone("partly", 2, ["c", "e"]),
    milestone("finished", 3, ["d"]),
    milestone("marked", 4, [], { done_at: hoursFromNow(-1) }),
  ]);
  expect(Object.fromEntries(items.map((item) => [item.milestone.id, item.sign]))).toEqual({
    finished: "done",
    marked: "done",
    partly: "under_way",
    started: "under_way",
    waiting: "not_started",
  });
});
