/** Row entry list for `e2e/inbox-approval-layout.stub.e2e.ts`: the Inbox over the stress layer,
 *  at 360 and 1440 px, with its open approval opened. The wide layout's reading column opens on
 *  the spec decision first, so the row reads the stress issue too; a session title names
 *  `INFRA-5206`, whose reference chip reads a summary Dispatch refuses.
 *
 *  The page sends no write: the approval's reading takes no read mark, and the Inbox draws no
 *  issue's read mark. */
import type { RowSpec } from "../types";
import { LAYOUT_STRESS_EVERY_PAGE } from "./issue-header-layout";

export const inboxApprovalLayoutRows: readonly RowSpec[] = [
  {
    file: "inbox-approval-layout.stub.e2e.ts",
    title:
      "an opened approval's pane never grows shorter from its skeleton to its document's text, and a resize of it raises no window error, at 360 and 1440 px @pr",
    state: "layout-stress",
    entries: [
      "smoke-whoami",
      "smoke-credential-requests",
      "smoke-pinned-issues",
      "layout-stress-agents",
      "layout-stress-projects",
      "layout-stress-priorities-summary",
      "layout-stress-me-agents-state",
      "layout-stress-latest-reply",
      "layout-stress-replies-inbox",
      "layout-stress-unknown-summary",
      "layout-stress-inbox",
      "layout-stress-issue",
      // The wide pane can settle on the first decision before the row opens the approval.
      "layout-stress-issue-spec",
      "layout-stress-issue-spec-text",
      "layout-stress-issue-spec-blocks",
      "layout-stress-issue-asks",
      "layout-stress-approval-spec",
      "layout-stress-approval-verification",
      "layout-stress-approval-spec-version",
      ...LAYOUT_STRESS_EVERY_PAGE,
    ],
  },
];
