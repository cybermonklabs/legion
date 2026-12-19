/** Row entry list for `e2e/text-typed-blocks.stub.e2e.ts`.
 *
 *  The row opens one issue's Conversation and expands the comment's thread. It sends no write the
 *  fixture answers: it stays on the Conversation long enough for the page's one-second dwell to
 *  send the issue's read mark, and claims nothing of that mark, so it leaves it unanswered, as the
 *  recording it replaced did by holding no answer for it. Having no answered write, it may take
 *  the empty ask threads of `CORE-1` from nav's state, as the layout rows do; the shell's reads,
 *  the project list and the issue's other empty lists are entries that name no id of a state. */
import type { RowSpec } from "../types";

export const textTypedBlocksRows: readonly RowSpec[] = [
  {
    file: "text-typed-blocks.stub.e2e.ts",
    title: "a comment's ask block shows the decision card @pr",
    state: "text-typed-blocks",
    entries: [
      "smoke-whoami",
      "smoke-credential-requests",
      "smoke-pinned-issues",
      "smoke-inbox",
      "smoke-me-agents-state",
      "smoke-me-replies-count",
      "smoke-asks-waiting-count",
      "smoke-priorities-summary",
      "smoke-agents",
      "smoke-me-state",
      "layout-projects",
      "theme-architecture-sources",
      "theme-issue-handoffs",
      "theme-issue-messages",
      "theme-issue-subscribers",
      "strikethrough-issue-asks",
      "nav-issue-ask-threads",
      "text-typed-blocks-issue",
      "text-typed-blocks-issue-comments-page",
      "text-typed-blocks-issue-comments",
      "text-typed-blocks-issue-events-first",
      "text-typed-blocks-issue-events-head",
      "text-typed-blocks-issue-events",
      "text-typed-blocks-agent-states",
    ],
    unanswered: ["PUT /api/v1/me/issues/{key}/state"],
  },
];
