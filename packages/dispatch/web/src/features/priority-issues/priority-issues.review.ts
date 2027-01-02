import type { ReviewRoute } from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "excluded",
    name: "priority-issues",
    pattern: "/priority-issues",
    reason:
      "A trial page. The review seed has no issue with the label priority and no milestones, " +
      "so it would show its empty state alone; the unit tests of the folder hold its rules.",
  },
];
