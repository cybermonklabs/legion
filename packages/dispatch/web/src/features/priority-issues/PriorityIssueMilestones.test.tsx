import { expect, test } from "bun:test";
import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { wallClock } from "../issue-page/plan-filter/gantt-time";
import { Work } from "./PriorityIssueMilestones";
import { milestoneLines } from "./priority-issue-lines";

const DAY = (at: number) => new Date(at).toISOString().slice(0, 10);

function read(extra: Partial<MilestoneRead>): MilestoneRead {
  return {
    ask_details: [],
    done_at: null,
    due_date: null,
    due_date_by: null,
    due_date_set_at: null,
    expected_at: null,
    expected_first_at: null,
    expected_set_at: null,
    expected_set_by: null,
    id: "m1",
    issue_details: [],
    issues: [],
    missing_tasks: [],
    name: "Milestone 1",
    omitted_issues: 0,
    order: 1,
    status: null,
    status_note: null,
    status_set_at: null,
    status_set_by: null,
    tasks: [],
    updated_at: "2027-01-01T00:00:00Z",
    updated_by: { id: "ann", kind: "user" } as MilestoneRead["updated_by"],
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
    ...extra,
  };
}

function drawWork(extra: Partial<MilestoneRead>) {
  const [line] = milestoneLines([read(extra)], undefined, 0, wallClock("UTC"), "ann", DAY);
  if (line === undefined) throw new Error("no line");
  return render(
    <MemoryRouter>
      <Work holders={undefined} line={line} wide />
    </MemoryRouter>
  );
}

test("members the reader may not see are counted, and never read as no work", () => {
  const hidden = drawWork({ omitted_issues: 1 });
  expect(screen.getByText("and 1 more")).toBeTruthy();
  expect(screen.queryByText("No issue does this yet")).toBeNull();
  hidden.unmount();
  drawWork({});
  expect(screen.getByText("No issue does this yet")).toBeTruthy();
});
