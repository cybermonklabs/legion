/** Row entry lists for `e2e/layout.stub.e2e.ts`.
 *
 *  Both rows read the Conversation of an issue whose newest conversation is a comment the reader
 *  has not read, and stay on it long enough for the page's one-second dwell to send the issue's
 *  read mark. The rows claim geometry and not that mark, so they leave it unanswered, as the
 *  recording they replaced did by holding no answer for it. */
import type { RowSpec } from "../types";

const FILE = "layout.stub.e2e.ts";

const READS = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-inbox",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "smoke-asks-waiting-count",
  "smoke-agents",
  "smoke-me-state",
  "theme-architecture-sources",
  "theme-issue-handoffs",
  "theme-issue-messages",
  "theme-issue-subscribers",
  "nav-issue-asks",
  "nav-issue-ask-threads",
  "layout-projects",
  "layout-issue",
  "layout-issue-comments-page",
  "layout-issue-comments",
  "layout-comment",
  "layout-issue-events-first",
  "layout-issue-events-head",
];

export const layoutRows: readonly RowSpec[] = [
  {
    file: FILE,
    title: "tablet keeps the Conversation readable and exposes the review sheet @pr",
    state: "layout",
    entries: [...READS, "smoke-pinned-issues", "smoke-priorities-summary"],
    unanswered: ["PUT /api/v1/me/issues/{key}/state"],
  },
  {
    file: FILE,
    title: "a comment deep link keeps the compact review-panel toggle hit-testable @pr",
    state: "layout",
    entries: READS,
    unanswered: ["PUT /api/v1/me/issues/{key}/state"],
  },
];
