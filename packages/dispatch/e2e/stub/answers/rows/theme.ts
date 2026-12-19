/** Row entry list for `e2e/theme.stub.e2e.ts`.
 *
 *  The row visits the Inbox, the spec and the Conversation of one issue, twice each way. The
 *  reader already holds the spec's read mark and the issue's read mark in this state
 *  (`states/theme.ts`), so the page sends neither and nothing is left `unanswered`. */
import type { RowSpec } from "../types";

export const themeRows: readonly RowSpec[] = [
  {
    file: "theme.stub.e2e.ts",
    title:
      "the Inbox, an issue's spec and its Conversation render each palette token in light and in dark @pr",
    state: "theme",
    entries: [
      "smoke-whoami",
      "smoke-credential-requests",
      "smoke-pinned-issues",
      "smoke-me-agents-state",
      "smoke-me-replies-count",
      "smoke-me-replies-inbox",
      "smoke-priorities-summary",
      "smoke-agents",
      "theme-projects",
      "theme-inbox",
      "theme-me-state",
      "theme-document-read",
      "theme-artifact",
      "theme-artifact-blocks",
      "theme-artifact-text",
      "theme-ask",
      "theme-ask-reads",
      "theme-issue",
      "theme-issue-asks",
      "theme-issue-ask-threads",
      "theme-issue-comments-page",
      "theme-issue-comments",
      "theme-issue-coverage",
      "theme-issue-decisions",
      "theme-issue-events-first",
      "theme-issue-events-after-head",
      "theme-issue-events-head",
      "theme-issue-handoffs",
      "theme-issue-messages",
      "theme-issue-subscribers",
      "theme-references",
      "theme-architecture-sources",
      "theme-agent-states",
      "theme-asks-waiting-count",
    ],
  },
];
