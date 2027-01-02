import { expect, test } from "bun:test";
import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { finishedCounts, finishedSince } from "./since-last-check";
import {
  childIssue,
  childTask,
  hoursFromNow,
  TIMELINE_NOW as NOW,
  pullRequest,
  timelineDocument,
  timelineRead,
  timelineTask,
} from "./timeline-fixture";

const HOUR = 3_600_000;
const CUT = NOW - 6 * HOUR;

function milestone(id: string, name: string, doneAt: string | null): MilestoneRead {
  return {
    ask_details: [],
    done_at: doneAt,
    due_date: null,
    due_date_by: null,
    due_date_set_at: null,
    expected_at: null,
    expected_first_at: null,
    expected_set_at: null,
    expected_set_by: null,
    id,
    issue_details: [],
    issues: [],
    missing_tasks: [],
    name,
    omitted_issues: 0,
    order: 1,
    status: null,
    status_note: null,
    status_set_at: null,
    status_set_by: null,
    tasks: [],
    updated_at: hoursFromNow(-100),
    updated_by: { id: "owner@example.com", kind: "user" },
    waits_for: {
      asks: [],
      issues: [],
      milestone_details: [],
      milestones: [],
      omitted_asks: 0,
      omitted_issues: 0,
      omitted_milestones: 0,
    },
    waits_until: null,
  };
}

test("only what finished at or after the last look counts: tasks done, milestones done, pull requests merged and child issues closed", () => {
  const read = timelineRead(
    [
      timelineTask("before", { done: true, done_at: hoursFromNow(-7) }),
      timelineTask("at-the-look", { done: true, done_at: new Date(CUT).toISOString() }),
      timelineTask("after", { done: true, done_at: hoursFromNow(-1) }),
      timelineTask("open"),
      childTask("CORE-9", "child-task", { done: true, done_at: hoursFromNow(-1) }),
    ],
    {
      child_issues: [
        childIssue("CORE-7", "done", { closed_at: hoursFromNow(-2) }),
        childIssue("CORE-8", "done", { closed_at: hoursFromNow(-9) }),
        childIssue("CORE-9", "in_progress"),
      ],
      outputs: [
        pullRequest(1, { merged_at: hoursFromNow(-3), state: "merged" }),
        pullRequest(2, { merged_at: hoursFromNow(-30), state: "merged" }),
        pullRequest(3, { state: "open" }),
        pullRequest(4, { closed_at: hoursFromNow(-1), state: "closed" }),
        timelineDocument("spec.md", -1),
      ],
    }
  );
  const milestones = [
    milestone("a", "First release", hoursFromNow(-2)),
    milestone("b", "Old one", hoursFromNow(-48)),
    milestone("c", "Open one", null),
  ];
  expect(finishedSince(read, milestones, CUT)).toEqual({
    children: ["Title of CORE-7"],
    milestones: ["First release"],
    pulls: [pullRequest(1).title],
    tasks: ["Task at-the-look", "Task after"],
  });
});

test("the counts name how many milestones, tasks and child issues finished and how many pull requests merged, and nothing where nothing finished", () => {
  const none = { children: [], milestones: [], pulls: [], tasks: [] };
  expect(finishedCounts(none)).toBe("");
  expect(
    finishedCounts({
      children: ["CORE-7", "CORE-8"],
      milestones: ["First release", "Second"],
      pulls: ["#1", "#2", "#3"],
      tasks: ["a"],
    })
  ).toBe("2 milestones, 1 task, 2 child issues, 3 pull requests merged");
  expect(finishedCounts({ ...none, pulls: ["#1"] })).toBe("1 pull request merged");
});
