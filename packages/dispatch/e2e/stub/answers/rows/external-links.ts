/** Row entry list for `e2e/external-links.stub.e2e.ts`.
 *
 *  The row lands on the issue's spec and opens the header's Details. It sends one write, the
 *  spec's read mark, and reads nothing the mark changes afterwards (one load of the page), so its
 *  list takes its other entries from `external-links` and from entries that name no id of any
 *  state: the shell's reads, the project list, and the empty asks, comments, decisions and
 *  subscribers of `CORE-1`. */
import type { RowSpec } from "../types";

export const externalLinksRows: readonly RowSpec[] = [
  {
    file: "external-links.stub.e2e.ts",
    title: "an unsafe stored external link is rendered as inert text @pr",
    state: "external-links",
    entries: [
      "smoke-whoami",
      "smoke-credential-requests",
      "smoke-pinned-issues",
      "smoke-inbox",
      "smoke-me-agents-state",
      "smoke-me-replies-count",
      "smoke-asks-waiting-count",
      "smoke-priorities-summary",
      "smoke-me-state",
      "layout-projects",
      "theme-architecture-sources",
      "strikethrough-issue-decisions",
      "theme-issue-subscribers",
      "polish-issue-comments",
      "strikethrough-issue-asks",
      "external-links-issue",
      "external-links-issue-coverage",
      "external-links-artifact",
      "external-links-artifact-blocks",
      "external-links-artifact-text",
      "external-links-document-read",
      "external-links-document-read-mark",
    ],
  },
];
