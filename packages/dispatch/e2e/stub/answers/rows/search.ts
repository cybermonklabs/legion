/** Row entry lists for `e2e/search.stub.e2e.ts`.
 *
 *  The desktop rows open the palette from the Inbox and search once each; they send no write. The
 *  phone row opens the comment hit of its search, which records that hit (`POST
 *  /api/v1/search-records/{id}/opened-hits`, answered as the server answers it), and reads nothing
 *  that write changes afterwards: the search records are read by no page. Its other entries are
 *  its own state's or name no id of a state. It lands on the comment's Conversation, whose dwell
 *  may send the issue read mark, which the row claims nothing of and leaves unanswered, as the
 *  recording it replaced aborted it. The shell's reads, the one project, the empty agent list and
 *  the project's architecture sources are the smoke, layout and theme families'. */
import type { RowSpec } from "../types";

const FILE = "search.stub.e2e.ts";

/** The Inbox's shell, on which the palette opens. */
const INBOX = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "smoke-inbox",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "smoke-asks-waiting-count",
  "smoke-me-replies-inbox",
  "smoke-priorities-summary",
  "layout-projects",
];

// Every query can reach the bar's 500 ms full tier while assertions or a screenshot run.

export const searchRows: readonly RowSpec[] = [
  {
    file: FILE,
    title: "the rail Search control opens the palette and Escape returns focus to it @pr",
    state: "search",
    entries: [...INBOX, "search-term-results", "search-term-whole"],
  },
  {
    file: FILE,
    title:
      "phone search rows are at least 44px, do not overflow, and a comment result opens Conversation @phone @phone-only @pr",
    state: "search-phone",
    entries: [
      ...INBOX,
      "smoke-agents",
      "smoke-me-state",
      "theme-architecture-sources",
      "search-phone-results",
      "search-phone-whole",
      "search-phone-opened-hit",
      "search-phone-comment",
      "search-phone-comment-issue",
      "search-phone-comment-issue-asks",
      "search-phone-comment-issue-ask-threads",
      "search-phone-comment-issue-comments-page",
      "search-phone-comment-issue-comments",
      "search-phone-comment-issue-events-first",
      "search-phone-comment-issue-events-head",
      "search-phone-comment-issue-handoffs",
      "search-phone-comment-issue-messages",
      "search-phone-comment-issue-subscribers",
    ],
    unanswered: ["PUT /api/v1/me/issues/{key}/state"],
  },
  {
    file: FILE,
    title: "no results and short queries are stated, not silent @pr",
    state: "search",
    entries: [...INBOX, "search-missing-results", "search-missing-whole"],
  },
  {
    file: FILE,
    title: "each palette group is named by its owner row @pr",
    state: "search-group",
    entries: [...INBOX, "search-group-results", "search-group-whole"],
  },
];
