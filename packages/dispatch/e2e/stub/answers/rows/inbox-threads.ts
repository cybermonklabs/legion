/** Row entry lists for `e2e/inbox-threads.stub.e2e.ts`.
 *
 *  The first two rows open the Inbox at the reading column's width, which opens its first row:
 *  the issue message under `?type=reply` in the first, and in the second whichever row each Type
 *  value leaves first, an Agent row, the answered question's thread or an approval request. Each
 *  is served what the column reads for those rows, the approval requests' spec and version
 *  included, which the column reads only once the selection has stood still. A thread the
 *  column shows is marked read once its newest reply has been on screen for a second, and an
 *  Agent row's replies the same way; no row claims anything of those marks, which the old
 *  fixture aborted, so each row leaves them unanswered. The deleted root's row draws the list at
 *  a phone's width, with no column, and sends no write. */
import type { RowSpec } from "../types";

const FILE = "inbox-threads.stub.e2e.ts";

export const inboxThreadsRows: readonly RowSpec[] = [
  {
    file: FILE,
    title: "the old Replies address opens the Inbox on its Reply rows, under one Inbox count @pr",
    state: "inbox-threads-replies",
    entries: [
      "smoke-whoami",
      "smoke-pinned-issues",
      "smoke-priorities-summary",
      "inbox-threads-replies-inbox",
      "inbox-threads-replies-credential-requests",
      "inbox-threads-replies-credential-capabilities",
      "inbox-threads-replies-agents",
      "inbox-threads-replies-agents-state",
      "inbox-threads-replies-count",
      "inbox-threads-replies-threads",
      "inbox-threads-replies-projects",
      "inbox-threads-replies-asks-waiting-count",
      "inbox-threads-replies-agent-states",
      "inbox-threads-replies-session-ask-counts",
      "inbox-threads-replies-message-issue",
      "inbox-threads-replies-messages",
      "inbox-threads-replies-message-unread",
    ],
    unanswered: ["PUT /api/v1/me/threads/{id}/read"],
  },
  {
    file: FILE,
    title:
      "the Type filter counts and narrows the one list of asks, approvals, replies and agent messages @pr",
    state: "inbox-threads-twelve",
    entries: [
      "smoke-whoami",
      "smoke-credential-requests",
      "smoke-pinned-issues",
      "smoke-priorities-summary",
      "inbox-threads-twelve-inbox",
      "inbox-threads-twelve-count",
      "inbox-threads-twelve-threads",
      "inbox-threads-twelve-agents-state",
      "inbox-threads-twelve-agents",
      "inbox-threads-twelve-projects",
      "inbox-threads-twelve-asks-waiting-count",
      "inbox-threads-twelve-agent-states",
      "inbox-threads-twelve-agent-messages",
      "inbox-threads-twelve-ask-thread",
      "inbox-threads-twelve-ask-unread",
      "inbox-threads-twelve-renewal-issue",
      "inbox-threads-twelve-renewal-comments",
      "inbox-threads-twelve-renewal-unread",
      "inbox-threads-twelve-build-issue",
      "inbox-threads-twelve-build-messages",
      "inbox-threads-twelve-build-unread",
      "inbox-threads-twelve-clock-spec",
      "inbox-threads-twelve-clock-version-1",
      "inbox-threads-twelve-runbook-spec",
      "inbox-threads-twelve-runbook-version-1",
    ],
    unanswered: ["PUT /api/v1/me/threads/{id}/read", "PUT /api/v1/me/agents/{session_id}/state"],
  },
  {
    file: FILE,
    title:
      "below 1280 px a deleted root's line ends in an ellipsis inside the row's title, however long the deleting name @phone @pr",
    state: "inbox-threads-deleted-root",
    entries: [
      "smoke-whoami",
      "smoke-credential-requests",
      "smoke-inbox",
      "smoke-asks-waiting-count",
      "smoke-me-agents-state",
      "inbox-threads-deleted-root-count",
      "inbox-threads-deleted-root-threads",
    ],
  },
];
