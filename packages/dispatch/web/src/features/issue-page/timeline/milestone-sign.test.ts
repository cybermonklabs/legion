import { expect, test } from "bun:test";
import type { MilestoneRead, TimelineTask } from "@legion/contracts/dispatch-api-v2";

import { wallClock } from "../plan-filter/gantt-time";
import { type MilestoneSign, signLook } from "./milestone-sign";
import { forecasts } from "./timeline-arithmetic";
import { hoursFromNow, TIMELINE_NOW as NOW, timelineRun, timelineTask } from "./timeline-fixture";
import { milestoneItems } from "./timeline-milestone-rows";

const UTC = wallClock("UTC");
const LEAD = { id: "lead@example.test", kind: "user" } as const;

function milestone(id: string, tasks: readonly string[], extra: Partial<MilestoneRead> = {}) {
  return {
    done_at: null,
    due_date: null,
    due_date_by: null,
    due_date_set_at: null,
    id,
    issue_details: [],
    missing_tasks: [],
    name: id,
    omitted_issues: 0,
    order: 0,
    status: null,
    status_note: null,
    status_set_at: null,
    status_set_by: null,
    tasks: [...tasks],
    updated_at: new Date(NOW).toISOString(),
    updated_by: { id: "architect", kind: "session" },
    ...extra,
  } as MilestoneRead;
}

function member(
  key: string,
  status: MilestoneRead["issue_details"][number]["status"],
  closed: number | null = null
): MilestoneRead["issue_details"][number] {
  return {
    closed_at: closed === null ? null : hoursFromNow(closed),
    due_date: null,
    key,
    started_at: null,
    status,
    title: `Issue ${key}`,
  };
}

function signs(
  tasks: readonly TimelineTask[],
  milestones: readonly MilestoneRead[]
): Record<string, MilestoneSign> {
  const items = milestoneItems(milestones, tasks, tasks, forecasts(tasks, NOW), NOW, UTC, null);
  return Object.fromEntries(items.map((item) => [item.milestone.id, item.sign]));
}

const RUNNING = timelineTask("run", { runs: [timelineRun("implement", -2, null)] });
const IDLE = timelineTask("idle");
const FINISHED = timelineTask("end", {
  done_at: hoursFromNow(-1),
  runs: [timelineRun("implement", -3, -1)],
});

test("done wins over the owner's status, the owner's status wins over what the tasks show, and the sign keeps who set it, when, the reason and what the tasks show", () => {
  const set = { status_set_at: hoursFromNow(-5), status_set_by: LEAD };
  expect(
    signs(
      [RUNNING, IDLE, FINISHED],
      [
        milestone("marked", ["run"], {
          done_at: hoursFromNow(-1),
          status: "blocked",
          status_note: "Keys",
        }),
        milestone("held", ["idle"], { ...set, status: "under_way" }),
        milestone("stopped", ["run"], { ...set, status: "blocked", status_note: "Keys" }),
        milestone("denied", ["run"], { ...set, status: "not_started" }),
        milestone("reopened", ["end"], { ...set, status: "under_way" }),
      ]
    )
  ).toEqual({
    denied: {
      by: "owner",
      found: { from: "tasks", kind: "under_way" },
      kind: "not_started",
      note: null,
      setAt: NOW - 5 * 3_600_000,
      setBy: LEAD,
    },
    held: {
      by: "owner",
      found: { from: "tasks", kind: "not_started" },
      kind: "under_way",
      note: null,
      setAt: NOW - 5 * 3_600_000,
      setBy: LEAD,
    },
    marked: { kind: "done" },
    reopened: {
      by: "owner",
      found: { from: "tasks", kind: "done" },
      kind: "under_way",
      note: null,
      setAt: NOW - 5 * 3_600_000,
      setBy: LEAD,
    },
    stopped: {
      by: "owner",
      found: { from: "tasks", kind: "under_way" },
      kind: "blocked",
      note: "Keys",
      setAt: NOW - 5 * 3_600_000,
      setBy: LEAD,
    },
  });
});

test("with no status, a milestone with tasks shows what its tasks show, and one with no tasks shows what its member issues show: all closed with none hidden is done, one closed or at work is under way", () => {
  expect(
    signs(
      [RUNNING, IDLE, FINISHED],
      [
        milestone("running", ["run", "idle"]),
        milestone("idle", ["idle"], { issue_details: [member("CORE-2", "done", -1)] }),
        milestone("finished", ["end"]),
        milestone("closed", [], {
          issue_details: [member("CORE-2", "done", -1), member("CORE-3", "done", -2)],
        }),
        milestone("hidden", [], {
          issue_details: [member("CORE-2", "done", -1)],
          omitted_issues: 1,
        }),
        milestone("working", [], {
          issue_details: [member("CORE-2", "needs_review"), member("CORE-3", "todo")],
        }),
        milestone("waiting", [], {
          issue_details: [member("CORE-2", "todo"), member("CORE-3", "backlog")],
        }),
        milestone("bare", []),
      ]
    )
  ).toEqual({
    bare: { by: "derived", found: { from: "nothing", kind: "not_started" }, kind: "not_started" },
    closed: { kind: "done" },
    finished: { kind: "done" },
    hidden: { by: "derived", found: { from: "issues", kind: "under_way" }, kind: "under_way" },
    idle: { by: "derived", found: { from: "tasks", kind: "not_started" }, kind: "not_started" },
    running: { by: "derived", found: { from: "tasks", kind: "under_way" }, kind: "under_way" },
    waiting: { by: "derived", found: { from: "issues", kind: "not_started" }, kind: "not_started" },
    working: { by: "derived", found: { from: "issues", kind: "under_way" }, kind: "under_way" },
  });
});

test("one look gives each sign its glyph, its colour, its state word and its words: blocked is the page's amber with its reason, never the failed red", () => {
  const blocked: MilestoneSign = {
    by: "owner",
    found: { from: "tasks", kind: "under_way" },
    kind: "blocked",
    note: "Waits for the keys.  ",
    setAt: undefined,
    setBy: undefined,
  };
  expect(signLook(blocked)).toEqual({
    glyph: "blocked",
    state: "Blocked",
    tone: "text-page-step",
    words: "Blocked: Waits for the keys.",
  });
  expect(signLook({ ...blocked, note: null }).words).toBe("Blocked.");
  expect(JSON.stringify(signLook(blocked))).not.toContain("failed");
  expect(signLook({ kind: "done" })).toEqual({
    glyph: "done",
    state: "Done",
    tone: "text-issue-ring-done",
    words: undefined,
  });
  expect(signLook({ ...blocked, kind: "under_way", note: null, setAt: NOW, setBy: LEAD })).toEqual({
    glyph: "testing",
    state: "Under way",
    tone: "text-issue-ring-active",
    words: undefined,
  });
  expect(
    signLook({
      by: "derived",
      found: { from: "nothing", kind: "not_started" },
      kind: "not_started",
    })
  ).toEqual({
    glyph: "backlog",
    state: "Not started",
    tone: "text-issue-ring-idle",
    words: undefined,
  });
});
