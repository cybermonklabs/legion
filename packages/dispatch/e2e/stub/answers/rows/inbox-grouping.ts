/** Row entry list for `e2e/inbox-grouping.stub.e2e.ts`.
 *
 *  The row loads the Inbox twice, under each banding, and walks every row with `j` and `k`. At
 *  the stubbed project's width the reading column draws the selected row's card, whose
 *  recipients read the subscribers of that row's issue or document, so the walk reads all three.
 *  It sends no write. Its other entries are the smoke family's shell reads and theme's `CORE-1`
 *  subscribers, which name no id of a state. */
import type { RowSpec } from "../types";

export const inboxGroupingRows: readonly RowSpec[] = [
  {
    file: "inbox-grouping.stub.e2e.ts",
    title:
      "the list bands by priority and by whose turn it is, and its rows stay one flat keyboard list @pr",
    state: "inbox-grouping",
    entries: [
      "smoke-whoami",
      "smoke-credential-requests",
      "smoke-pinned-issues",
      "smoke-me-agents-state",
      "smoke-me-replies-count",
      "smoke-me-replies-inbox",
      "smoke-priorities-summary",
      "smoke-agents",
      "theme-issue-subscribers",
      "inbox-grouping-inbox",
      "inbox-grouping-projects",
      "inbox-grouping-steady-subscribers",
      "inbox-grouping-document-subscribers",
      "inbox-grouping-asks-waiting-count",
      "inbox-grouping-agent-states",
    ],
  },
];
