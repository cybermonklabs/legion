import { expect, test } from "bun:test";
import type { MilestoneRead, TimelineTask } from "@legion/contracts/dispatch-api-v2";

import { HOUR, wallClock } from "../plan-filter/gantt-time";
import { asksForReader } from "./milestone-asks";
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
  expect(firstOpenMilestone(items)).toBe("milestone:started");
  expect(firstOpenMilestone(itemsOf(tasks, [milestone("waiting", 0, ["a"])]))).toBeUndefined();
});

test("a milestone's bar is worked from its first run to now, or to the day it was marked done, then outlined from now to the owner's expected time; one not started that waits for another starts at that one's expected time, and one with no expected time has no outline", () => {
  const a = timelineTask("a", {
    estimate_minutes: 10 * 60,
    runs: [timelineRun("plan", -9, -8), timelineRun("implement", -6, null)],
  });
  const b = timelineTask("b", { estimate_minutes: 2 * 60, needs: ["a"] });
  const c = timelineTask("c", {
    done_at: hoursFromNow(-3),
    runs: [timelineRun("implement", -5, -3)],
  });
  const e = timelineTask("e", { estimate_minutes: 60 });
  const items = itemsOf(
    [a, b, c, e],
    [
      milestone("started", 1, ["a"], { expected_at: hoursFromNow(10) } as Partial<MilestoneRead>),
      milestone("waiting", 2, ["b"], { expected_at: hoursFromNow(30) } as Partial<MilestoneRead>),
      milestone("done", 0, ["c"], { done_at: hoursFromNow(-2) }),
      milestone("unsized", 3, ["e"]),
      milestone("members", 4, [], {
        expected_at: hoursFromNow(40),
        waits_for: {
          issues: ["OTHER-9"],
          milestones: ["OTHER-4/review", "started"],
          omitted_issues: 2,
        },
      } as Partial<MilestoneRead>),
    ]
  );
  const byId = new Map(items.map((item) => [item.milestone.id, item]));
  expect(byId.get("started")?.spans).toEqual({
    expected: { from: NOW, to: at(10) },
    worked: { from: at(-6), to: NOW },
  });
  expect(byId.get("waiting")?.spans).toEqual({
    expected: { from: at(10), to: at(30) },
    worked: undefined,
  });
  expect(byId.get("done")?.spans).toEqual({
    expected: undefined,
    worked: { from: at(-5), to: at(-2) },
  });
  expect(byId.get("unsized")?.spans).toEqual({ expected: undefined, worked: undefined });
  expect(byId.get("members")?.spans).toEqual({
    expected: { from: at(10), to: at(40) },
    worked: undefined,
  });
  expect(byId.get("members")?.waitsForIssues).toEqual(["OTHER-9"]);
  expect(byId.get("members")?.waitsForMilestones.map((wait) => wait.name)).toEqual(["started"]);
  expect(byId.get("members")?.waitsMore).toBe(2);
  expect(
    milestoneArrows(items).map((arrow) => [arrow.from, arrow.to, arrow.fromAt, arrow.toAt])
  ).toEqual([
    ["milestone:started", "milestone:waiting", at(10), at(10)],
    ["milestone:started", "milestone:members", at(10), at(10)],
  ]);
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
  const dated = (hours: number) => ({ expected_at: hoursFromNow(hours) }) as Partial<MilestoneRead>;
  const items = itemsOf(tasks, [
    milestone("A", 0, ["a1", "a2"], dated(5)),
    milestone("B", 1, ["b1", "b2"], dated(10)),
    milestone("D", 2, ["d"], dated(5)),
    milestone("C", 3, ["c1"], dated(10)),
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
  const dated = (hours: number) => ({ expected_at: hoursFromNow(hours) }) as Partial<MilestoneRead>;
  const items = itemsOf(tasks, [
    milestone("A", 0, ["a1"], dated(5)),
    milestone("B", 1, ["b1", "b2"], dated(10)),
    milestone("C", 2, ["c1", "c2"], dated(5)),
    milestone("D", 3, ["d1", "d2"], dated(5)),
    milestone("E", 4, ["e1"], dated(5)),
    milestone("F", 5, ["f1"], dated(10)),
  ]);
  expect(milestoneArrows(items).map((arrow) => `${arrow.from} ${arrow.to}`)).toEqual([
    "milestone:E milestone:F",
  ]);
  expect(
    Object.fromEntries(
      items.map((item) => [item.milestone.id, item.waitsForMilestones.map((wait) => wait.name)])
    )
  ).toEqual({
    A: [],
    B: ["A"],
    C: ["D"],
    D: ["C"],
    E: [],
    F: ["E"],
  });
});

test("the owner's status decides whether a waiting milestone has started: marked under way it draws no arrow and its outline starts now; marked blocked it still waits as its tasks show", () => {
  const tasks = [
    timelineTask("a1", { estimate_minutes: 60 }),
    timelineTask("b1", { estimate_minutes: 60, needs: ["a1"] }),
    timelineTask("c1", { estimate_minutes: 60, needs: ["a1"] }),
  ];
  const items = itemsOf(tasks, [
    milestone("A", 0, ["a1"], { expected_at: hoursFromNow(5) }),
    milestone("B", 1, ["b1"], { expected_at: hoursFromNow(10), status: "under_way" }),
    milestone("C", 2, ["c1"], { expected_at: hoursFromNow(10), status: "blocked" }),
  ]);
  expect(milestoneArrows(items).map((arrow) => `${arrow.from} ${arrow.to}`)).toEqual([
    "milestone:A milestone:C",
  ]);
  expect(
    Object.fromEntries(items.map((item) => [item.milestone.id, item.spans.expected?.from]))
  ).toEqual({ A: NOW, B: NOW, C: at(5) });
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
  expect(Object.fromEntries(items.map((item) => [item.milestone.id, item.sign.kind]))).toEqual({
    finished: "done",
    marked: "done",
    partly: "under_way",
    started: "under_way",
    waiting: "not_started",
  });
});

test("a milestone lists the questions it waits for in their order with the number left out, and the reader's are its open ones asked of the reader while it is still to deliver", () => {
  const tasks = [
    timelineTask("a", { estimate_minutes: 60 }),
    timelineTask("b", { done_at: hoursFromNow(-1), runs: [timelineRun("implement", -3, -1)] }),
  ];
  const ask = (id: string, state: "answered" | "open" | "resolved", recipient: string | null) => ({
    id,
    issue_key: "CORE-9",
    recipient,
    state,
    title: `Question ${id}`,
  });
  const details = [
    ask("q1", "open", "lead@example.test"),
    ask("q2", "open", "lead@example.test"),
    ask("q3", "answered", "lead@example.test"),
    ask("q4", "open", "other@example.test"),
    ask("q5", "resolved", "lead@example.test"),
    ask("q9", "open", "lead@example.test"),
  ];
  const waits = {
    asks: ["q2", "q1", "q3", "q4", "q5"],
    issues: [],
    milestone_details: [],
    milestones: [],
    omitted_asks: 2,
    omitted_issues: 0,
    omitted_milestones: 0,
  };
  const items = itemsOf(tasks, [
    milestone("open", 0, ["a"], { ask_details: details, waits_for: waits }),
    milestone("done", 1, ["b"], { ask_details: details, waits_for: waits }),
    milestone("none", 2, []),
  ]);
  const byId = (id: string) => {
    const item = items.find((one) => one.milestone.id === id);
    if (item === undefined) throw new Error(`no milestone ${id}`);
    return item;
  };
  const open = byId("open");
  expect(open.asks.map((one) => [one.id, one.state])).toEqual([
    ["q2", "open"],
    ["q1", "open"],
    ["q3", "answered"],
    ["q4", "open"],
    ["q5", "resolved"],
  ]);
  expect(open.asksMore).toBe(2);
  const mine = (id: string, reader: string | undefined) =>
    asksForReader(byId(id).milestone, byId(id).standing, reader).map((one) => one.id);
  expect(mine("open", "lead@example.test")).toEqual(["q2", "q1"]);
  expect(mine("open", "other@example.test")).toEqual(["q4"]);
  expect(mine("open", undefined)).toEqual([]);
  expect(mine("done", "lead@example.test")).toEqual([]);
  expect(byId("none").asks).toEqual([]);
  expect(byId("none").asksMore).toBe(0);
});

test("a milestone names the current claim task by its bare ID and leaves earlier runs outside", () => {
  const claimed = timelineTask("claim/build", {
    claim: { started_at: null, state: "not_started", steps: [], task_id: "build" },
    label: "build",
  });
  const other = timelineTask("claim/ship", {
    claim: { started_at: null, state: "not_started", steps: [], task_id: "ship" },
    label: "ship",
  });
  const earlier = timelineTask("build", { done: true });
  const tasks = [earlier, claimed, other];
  const items = itemsOf(tasks, [milestone("first", 0, ["build"])]);
  expect(
    items.map((item) => [item.standing.found.map((task) => task.key), item.standing.unseen])
  ).toEqual([[["claim/build"], 0]]);
  expect(items[0]?.tasks.map((task) => task.key)).toEqual(["claim/build"]);
  expect(outsideMilestones(tasks, items).map((task) => task.key)).toEqual(["build", "claim/ship"]);
});
