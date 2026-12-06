/** Row entry lists for `e2e/inbox-reading-pane.stub.e2e.ts`.
 *
 *  Every row reads the Inbox of the one state and draws cards, each of which reads its
 *  question's subscribers. A row that stands on a question with the reading column beside the
 *  list may stand there past the column's settle delay, so each row is served what the column
 *  reads for any question it selects: the decision block's issue, spec, blocks, text and ask, and
 *  each approval request's document and versions, whether or not its recording held them (the
 *  recordings show the column settling only where the row lingered). The drawer row also opens
 *  the decision block's issue on its Spec tab, whose reads are its own; that tab sends the spec's
 *  read mark, which the row claims nothing of, so it leaves the mark unanswered, as threads-order
 *  leaves its thread's mark, and no row sends a write the fixture answers. No row reads what the
 *  live editor draws, so none is served a document entry, as the recordings held no socket. The
 *  shell's reads are the smoke family's, which name no id of a state. */
import type { RowSpec } from "../types";

const FILE = "inbox-reading-pane.stub.e2e.ts";

/** The Inbox, its cards and its reading column, at any width. */
const INBOX = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "smoke-me-replies-inbox",
  "smoke-priorities-summary",
  "smoke-agents",
  "inbox-reading-pane-projects",
  "inbox-reading-pane-inbox",
  "inbox-reading-pane-decision-subscribers",
  "inbox-reading-pane-approval-subscribers",
  "inbox-reading-pane-lease-subscribers",
  "inbox-reading-pane-anchored-subscribers",
  "inbox-reading-pane-plain-subscribers",
  "inbox-reading-pane-document-subscribers",
  "inbox-reading-pane-decision-issue",
  "inbox-reading-pane-decision-issue-asks",
  "inbox-reading-pane-decision-spec",
  "inbox-reading-pane-decision-spec-blocks",
  "inbox-reading-pane-decision-spec-text",
  "inbox-reading-pane-decision-ask",
  "inbox-reading-pane-approval-spec",
  "inbox-reading-pane-approval-version-3",
  "inbox-reading-pane-approval-version-4",
  "inbox-reading-pane-lease-spec",
  "inbox-reading-pane-lease-version-1",
];

/** What the decision block's issue page reads besides what the column does. */
const DECISION_ISSUE_PAGE = [
  "smoke-me-state",
  "inbox-reading-pane-architecture-sources",
  "inbox-reading-pane-decision-issue-comments",
  "inbox-reading-pane-decision-issue-coverage",
  "inbox-reading-pane-decision-issue-decisions",
  "inbox-reading-pane-decision-document-read",
];

export const inboxReadingPaneRows: readonly RowSpec[] = [
  {
    file: FILE,
    title: "the reading pane shows an anchored question and a question in no document as cards @pr",
    state: "inbox-reading-pane",
    entries: INBOX,
  },
  {
    file: FILE,
    title: "the arrow keys, j, k, Enter and ?item= drive the reading pane @pr",
    state: "inbox-reading-pane",
    entries: INBOX,
  },
  {
    file: FILE,
    title:
      "below 1280 px the Inbox reads the row it opens in place of the list, and the drawer keeps the card @phone @pr",
    state: "inbox-reading-pane",
    entries: [...INBOX, ...DECISION_ISSUE_PAGE],
    unanswered: ["PUT /api/v1/me/documents/{id}/read"],
  },
  {
    file: FILE,
    title:
      "a short row's checkbox takes a press anywhere in a 44 px square, beside the column and below it @phone @pr",
    state: "inbox-reading-pane",
    entries: INBOX,
  },
];
