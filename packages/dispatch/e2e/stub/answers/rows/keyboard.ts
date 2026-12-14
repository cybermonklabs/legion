/** Row entry lists for `e2e/keyboard.stub.e2e.ts`.
 *
 *  No row sends a write it waits on. The row that ends on the issue `o` opens leaves its
 *  Conversation's read mark, which a dwell may send after the row has read its address,
 *  unanswered, as the base aborted it; it claims nothing of that mark. The shell's reads are the
 *  smoke family's entries, and the one project of the board, the empty architecture sources and
 *  the issue's empty comments, handoffs, messages and subscribers are the layout, theme and polish
 *  families', which name no id of a state. */
import type { RowSpec } from "../types";

const FILE = "keyboard.stub.e2e.ts";

/** What every page reads in the shell at 1280 px. */
const SHELL = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "smoke-priorities-summary",
];

/** The Inbox and the Agents page, with nothing seeded. */
const EMPTY_PAGES = [
  ...SHELL,
  "smoke-inbox",
  "smoke-me-replies-inbox",
  "smoke-projects",
  "smoke-agents",
  "smoke-asks-waiting-count",
  "keyboard-chord-session-ask-counts",
];

/** The Inbox of the two questions, and the subscribers the reading column's card reads. */
const ASKS_INBOX = [
  ...SHELL,
  "smoke-me-replies-inbox",
  "smoke-agents",
  "keyboard-asks-projects",
  "keyboard-asks-inbox",
  "theme-issue-subscribers",
  "keyboard-asks-asks-waiting-count",
  "keyboard-asks-agent-states",
];

export const keyboardRows: readonly RowSpec[] = [
  {
    file: FILE,
    title: "g then i goes to the Inbox, showing the pending chord until it completes @pr",
    state: "keyboard-chord",
    entries: EMPTY_PAGES,
  },
  {
    file: FILE,
    title: "an unfinished chord expires after a second and the next key stands alone @pr",
    state: "keyboard-chord",
    entries: EMPTY_PAGES,
  },
  {
    file: FILE,
    title:
      "? lists the registry with unavailable rows greyed, filters live, and Escape returns to the row @pr",
    state: "keyboard-asks",
    entries: ASKS_INBOX,
  },
  {
    file: FILE,
    title:
      "j/k move the reading column's selection, digits pick its options, Enter and Escape move between row and answer, y copies the ask's reference, o opens the issue @pr",
    state: "keyboard-asks",
    entries: [
      ...ASKS_INBOX,
      "smoke-me-state",
      "theme-architecture-sources",
      "keyboard-asks-issue",
      "keyboard-asks-issue-asks",
      "keyboard-asks-issue-ask-threads",
      "keyboard-asks-ask",
      "keyboard-asks-issue-events-first",
      "keyboard-asks-issue-events-head",
      "polish-issue-comments",
      "theme-issue-handoffs",
      "theme-issue-messages",
    ],
    unanswered: ["PUT /api/v1/me/issues/{key}/state"],
  },
  {
    file: FILE,
    title:
      "board focus roves with j/k/h/l over cards, empty columns and the Done rail, and ? lists the Board and Project scopes @pr",
    state: "keyboard-board",
    // The project's Inbox before the reader's: an entry that names no query answers a read of
    // its route with any query, so the one that names `project=CORE` comes first.
    entries: [
      "keyboard-board-project-inbox",
      ...SHELL,
      "smoke-inbox",
      "smoke-me-state",
      "layout-projects",
      "theme-architecture-sources",
      "keyboard-board-issues",
      "keyboard-board-open-issues",
      "smoke-asks-waiting-count",
      "keyboard-board-project-asks-waiting-count",
    ],
  },
];
