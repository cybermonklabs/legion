/** Row entry list for `e2e/unknown-directive.stub.e2e.ts`.
 *
 *  The row opens one issue's Conversation and reads its cards. It sends no write the fixture
 *  answers: it stays on the Conversation long enough for the page's one-second dwell to send the
 *  issue's read mark, and claims nothing of that mark, so it leaves it unanswered, as the
 *  recording it replaced did by holding no answer for it. The shell's reads and the issue's empty
 *  handoffs and subscribers are entries that name no id of a state. */
import type { RowSpec } from "../types";

export const unknownDirectiveRows: readonly RowSpec[] = [
  {
    file: "unknown-directive.stub.e2e.ts",
    title:
      "Conversation draws an unknown or broken block as formatted markdown with its fence lines as text, in a comment, a message and an ask, after a lone carriage return and after a byte-order mark @pr",
    state: "unknown-directive",
    entries: [
      "smoke-whoami",
      "smoke-credential-requests",
      "smoke-pinned-issues",
      "smoke-me-agents-state",
      "smoke-me-replies-count",
      "smoke-priorities-summary",
      "smoke-agents",
      "smoke-me-state",
      "theme-architecture-sources",
      "theme-issue-handoffs",
      "theme-issue-subscribers",
      "unknown-directive-projects",
      "unknown-directive-inbox",
      "unknown-directive-issue",
      "unknown-directive-issue-asks",
      "unknown-directive-issue-ask-threads",
      "unknown-directive-container-ask",
      "unknown-directive-broken-ask",
      "unknown-directive-reads",
      "unknown-directive-issue-comments-page",
      "unknown-directive-issue-comments",
      "unknown-directive-issue-messages",
      "unknown-directive-issue-events-first",
      "unknown-directive-issue-events-head",
      "unknown-directive-agent-states",
      "unknown-directive-asks-waiting-count",
    ],
    unanswered: ["PUT /api/v1/me/issues/{key}/state"],
  },
];
