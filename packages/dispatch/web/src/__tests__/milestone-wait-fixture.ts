import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";

const noWaits: MilestoneRead["waits_for"] = {
  asks: [],
  issues: [],
  milestone_details: [],
  milestones: [],
  omitted_asks: 0,
  omitted_issues: 0,
  omitted_milestones: 0,
};

const review = {
  done_at: null,
  due_date: null,
  expected_at: null,
  id: "review",
  issue_closed_at: null,
  issue_key: "SHIP-9",
  issue_status: "in_progress",
  issue_title: "Ship the image",
  missing: false,
  name: "Review",
  ref: "SHIP-9/review",
  status: null,
} satisfies MilestoneRead["waits_for"]["milestone_details"][number];

interface MilestoneWaitCase {
  readonly name: string;
  readonly waits: MilestoneRead["waits_for"];
  readonly labels: string[];
  readonly members?: MilestoneRead["issue_details"];
}

export const milestoneWaitCases: MilestoneWaitCase[] = [
  {
    name: "one visible and one hidden milestone",
    waits: {
      ...noWaits,
      milestone_details: [review],
      milestones: [review.ref],
      omitted_milestones: 1,
    },
    labels: ["Needs SHIP-9: Review and 1 more"],
  },
  {
    name: "one hidden milestone alone",
    waits: { ...noWaits, omitted_milestones: 1 },
    labels: ["Needs 1 milestone not shown"],
  },
  {
    name: "two hidden milestones alone",
    waits: { ...noWaits, omitted_milestones: 2 },
    labels: ["Needs 2 milestones not shown"],
  },
  {
    name: "one hidden issue alone",
    waits: { ...noWaits, omitted_issues: 1 },
    labels: ["Needs 1 issue not shown"],
  },
  {
    name: "one hidden issue and one hidden milestone",
    waits: { ...noWaits, omitted_issues: 1, omitted_milestones: 1 },
    labels: ["Needs 1 issue not shown", "Needs 1 milestone not shown"],
  },
  {
    name: "both kinds of hidden waits with a visible member issue",
    waits: { ...noWaits, omitted_issues: 1, omitted_milestones: 1 },
    labels: ["Needs 1 issue not shown", "Needs 1 milestone not shown"],
    members: [
      {
        closed_at: null,
        due_date: null,
        key: "CORE-2",
        started_at: null,
        status: "in_progress",
        title: "Prepare shipment",
      },
    ],
  },
];

export function milestoneWithWaits(
  waits: MilestoneRead["waits_for"],
  members: MilestoneRead["issue_details"] = []
): MilestoneRead {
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
    issue_details: members,
    issues: members.map(({ key }) => key),
    missing_tasks: [],
    name: "Publish sample",
    omitted_issues: 0,
    order: 1,
    status: null,
    status_note: null,
    status_set_at: null,
    status_set_by: null,
    tasks: [],
    updated_at: "2027-01-01T00:00:00Z",
    updated_by: { id: "alice", kind: "user" },
    waits_for: waits,
    waits_until: null,
  };
}

export function renderedMilestoneWaits(row: Element): string[] {
  return Array.from(row.querySelectorAll("span"), (span) => span.textContent ?? "").filter((text) =>
    /^(Needs |Waits for |and \d+ more)/u.test(text)
  );
}
