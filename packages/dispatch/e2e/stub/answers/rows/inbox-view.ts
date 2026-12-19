/** Row entry lists for `e2e/inbox-view.stub.e2e.ts`.
 *
 *  Every row opens the Inbox at the reading column's width, whose column opens the P0 question and
 *  reads `CORE-1`'s subscribers for its card (theme's entry, which names no id of a state), and
 *  the shell's reads are the smoke family's. No row moves the column off that question but the
 *  band row: folding the P0 band hands the selection to the decision block below it, and the
 *  reload opens on the block with that band still folded, so that row is served what the column
 *  reads of the block, its spec included once the selection has stood still. The fields row opens
 *  the Assignee field, which reads the people who have signed in. No row sends a write. */
import type { RowSpec } from "../types";

const FILE = "inbox-view.stub.e2e.ts";

const SHARED = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "smoke-priorities-summary",
  "theme-issue-subscribers",
  "inbox-view-inbox",
  "inbox-view-count",
  "inbox-view-threads",
  "inbox-view-agents-state",
  "inbox-view-agents",
  "inbox-view-asks-waiting-count",
  "inbox-view-agent-states",
  "inbox-view-projects",
] as const;

export const inboxViewRows: readonly RowSpec[] = [
  {
    file: FILE,
    title:
      "a row wears its marks without overlap, shows its issue key whole, and the bar holds the switch, Filter, View and More, with New message last @pr",
    state: "inbox-view",
    entries: SHARED,
  },
  {
    file: FILE,
    title: "each of the five fields filters, bands and orders the list @pr",
    state: "inbox-view",
    entries: [...SHARED, "inbox-view-users"],
  },
  {
    file: FILE,
    title: "a band folds and stays folded, and a thread the reader has read stays in the list @pr",
    state: "inbox-view",
    entries: [
      ...SHARED,
      "inbox-view-decision-issue",
      "inbox-view-decision-spec",
      "inbox-view-decision-spec-text",
      "inbox-view-decision-spec-blocks",
      "inbox-view-decision-issue-asks",
      "inbox-view-decision-ask",
    ],
  },
  {
    file: FILE,
    title:
      "the divider resizes the two columns, the width survives a reload, and the pane opens at about 60% @pr",
    state: "inbox-view",
    entries: SHARED,
  },
];
