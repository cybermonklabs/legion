/** Row entry list for `e2e/plan-tab.stub.e2e.ts`.
 *
 *  The row loads the issue's Plan tab once and sends no write: the Plan tab is a view, which
 *  draws no issue read mark (`slots/foot.tsx`), and no spec is open to mark read. The shell's
 *  reads are the smoke family's, which name no id of a state; the rest are the family's own. The
 *  page's hidden live editor opens the plan's `/ws/doc` room, and no row reads what it draws, so
 *  the row is served no document entry, as the recording it replaced held no socket. */
import type { RowSpec } from "../types";

export const planTabRows: readonly RowSpec[] = [
  {
    file: "plan-tab.stub.e2e.ts",
    title:
      "the Plan tab shows each plan task with the requirements it serves and the tasks it needs, and the plan review's approval @pr",
    state: "plan-tab",
    entries: [
      "smoke-whoami",
      "smoke-credential-requests",
      "smoke-pinned-issues",
      "smoke-inbox",
      "smoke-me-agents-state",
      "smoke-me-replies-count",
      "smoke-priorities-summary",
      "smoke-me-state",
      "plan-tab-projects",
      "plan-tab-architecture-sources",
      "plan-tab-issue",
      "plan-tab-issue-asks",
      "plan-tab-issue-comments",
      "plan-tab-issue-subscribers",
      "plan-tab-issue-summary",
      "plan-tab-plan",
      "plan-tab-plan-blocks",
      "plan-tab-plan-text",
      "plan-tab-routes-references",
      "plan-tab-panel-references",
      "plan-tab-tab-requirement-references",
      "plan-tab-approval-requirement-references",
    ],
  },
];
