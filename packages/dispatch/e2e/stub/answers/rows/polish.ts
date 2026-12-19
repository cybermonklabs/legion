/** Row entry list for `e2e/polish.stub.e2e.ts`.
 *
 *  The row sends one write, the spec's read mark, when it opens the issue, and reads nothing the
 *  mark changes afterwards (it stays in the app after its first load), so its list takes its
 *  other entries from `polish` and from entries that name no id of any state. The pinned issues'
 *  entry comes before the project's issues, which names no query and so would answer it too. */
import type { RowSpec } from "../types";

export const polishRows: readonly RowSpec[] = [
  {
    file: "polish.stub.e2e.ts",
    title:
      "project filters stay collapsed until needed and margin asks use the compact composer @pr",
    state: "polish",
    entries: [
      "smoke-whoami",
      "smoke-credential-requests",
      "smoke-pinned-issues",
      "smoke-me-agents-state",
      "smoke-me-replies-count",
      "polish-asks-waiting-count",
      "smoke-me-replies-inbox",
      "smoke-priorities-summary",
      "smoke-agents",
      "polish-agent-states",
      "polish-session-ask-counts",
      "smoke-me-state",
      "theme-projects",
      "theme-architecture-sources",
      "polish-issue-decisions",
      "theme-issue-subscribers",
      "polish-project-filtered-issues",
      "polish-project-frontend-issues",
      "polish-project-open-issues",
      "polish-project-issues",
      "polish-project-inbox",
      "polish-project-asks-waiting-count",
      "polish-inbox",
      "polish-issue",
      "polish-issue-asks",
      "polish-issue-comments",
      "polish-issue-coverage",
      "polish-artifact",
      "polish-artifact-blocks",
      "polish-artifact-text",
      "polish-document-read",
      "polish-document-read-mark",
    ],
  },
];
