/** Row entry lists for `e2e/keyboard-inbox.stub.e2e.ts`.
 *
 *  No row sends a write the server takes. The two bulk snooze rows send one snooze per marked ask,
 *  each refused: the first row's first ask on a signed-out session (`keyboard-inbox`) and its
 *  second an ask the server does not hold (`keyboard-inbox-unknown-asks`), the Escape row's two
 *  both the latter. A row whose writes are all refused may take entries of several states
 *  (inventory test row 8). The row under a wider filter watches the snooze of the ask it hides
 *  only to show that none is sent, so the snooze is left unanswered, as the base aborted it.
 *
 *  Each Inbox row is served the subscribers of every question its reading column can open, since
 *  the column reads them as its selection moves. The pane rows are served the approval document's
 *  reads, which the pane makes once its selection has stood on the request for 200 ms. The shell's
 *  reads are the smoke family's entries. */
import type { RowSpec } from "../types";

const FILE = "keyboard-inbox.stub.e2e.ts";

/** What every Inbox reads in the shell at 1280 px. */
const SHELL = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "smoke-me-replies-inbox",
  "smoke-priorities-summary",
  "smoke-agents",
];

/** The plain Inbox of three asks, with each question's subscribers, the asks part of the Inbox
 *  number and the asking session's state. */
const PLAIN = [
  ...SHELL,
  "keyboard-inbox-inbox",
  "keyboard-inbox-projects",
  "theme-issue-subscribers",
  "inbox-grouping-steady-subscribers",
  "keyboard-inbox-third-subscribers",
  "keyboard-inbox-asks-waiting-count",
  "keyboard-inbox-agent-states",
];

/** An Inbox of two asks on `CORE-1` and `CORE-2`, the project holding both. */
const TWO_ASKS = [
  ...SHELL,
  "keyboard-asks-projects",
  "theme-issue-subscribers",
  "inbox-grouping-steady-subscribers",
];

/** The reading pane's Inbox, its two questions' subscribers, the approval document, the asks part
 *  of the Inbox number and the asking session's state. */
const PANE = [
  ...SHELL,
  "keyboard-inbox-pane-inbox",
  "keyboard-inbox-pane-projects",
  "keyboard-inbox-pane-approval-subscribers",
  "keyboard-inbox-pane-card-subscribers",
  "keyboard-inbox-pane-spec",
  "keyboard-inbox-pane-spec-version-1",
  "keyboard-inbox-pane-asks-waiting-count",
  "keyboard-inbox-pane-agent-states",
];

export const keyboardInboxRows: readonly RowSpec[] = [
  {
    file: FILE,
    title: "a bulk snooze refused two different ways names the first reason and says so @pr",
    state: "keyboard-inbox",
    entries: [...PLAIN, "keyboard-inbox-snooze-signed-out", "keyboard-inbox-snooze-missing-second"],
  },
  {
    file: FILE,
    title: "keys still work with a pointer-ticked checkbox holding focus @pr",
    state: "keyboard-inbox",
    entries: PLAIN,
  },
  {
    file: FILE,
    title: "Escape leaves the bulk picker for the row it was opened from, keeping the marks @pr",
    state: "keyboard-inbox",
    entries: PLAIN,
  },
  {
    file: FILE,
    title: "Escape inside the assignee popover closes it and clears nothing @pr",
    state: "keyboard-inbox",
    // The people the filter offers, and `CORE-1` and its spec, which a hover over its row reads
    // once the popover's panel closes under the pointer.
    entries: [
      ...PLAIN,
      "keyboard-inbox-users",
      "keyboard-inbox-first-issue",
      "keyboard-inbox-first-spec-text",
    ],
  },
  {
    file: FILE,
    title: "each row's controls are named after its own ask @pr",
    state: "keyboard-inbox-twins",
    entries: [
      ...SHELL,
      "keyboard-inbox-twins-inbox",
      "keyboard-inbox-projects",
      "theme-issue-subscribers",
      "inbox-grouping-steady-subscribers",
      "keyboard-inbox-twins-asks-waiting-count",
      "keyboard-inbox-twins-agent-states",
    ],
  },
  {
    file: FILE,
    title:
      "a mark made under a wider filter neither counts nor snoozes once its row is out of the list @pr",
    state: "keyboard-inbox-assignee",
    entries: [
      ...TWO_ASKS,
      "keyboard-inbox-assignee-inbox",
      "keyboard-inbox-users",
      "keyboard-inbox-assignee-asks-waiting-count",
      "keyboard-inbox-assignee-agent-states",
    ],
    unanswered: ["PUT /api/v1/me/asks/{id}/snooze"],
  },
  {
    file: FILE,
    title: "a mark made outside the agent filter does not count inside it @pr",
    state: "keyboard-inbox-agent-filter",
    entries: [
      ...TWO_ASKS,
      "keyboard-inbox-agent-filter-inbox",
      "keyboard-inbox-agent-filter-asks-waiting-count",
      "keyboard-inbox-agent-filter-agent-states",
      "keyboard-inbox-agent-filter-agent-states-2",
    ],
  },
  {
    file: FILE,
    title: "Escape dismisses a refusal the reader has already unticked @pr",
    state: "keyboard-inbox",
    entries: [
      ...PLAIN,
      "keyboard-inbox-snooze-missing-first",
      "keyboard-inbox-snooze-missing-second",
    ],
  },
  {
    file: FILE,
    title: "h does not pull the reader out of an ask they are answering @pr",
    state: "keyboard-inbox-answering",
    entries: [
      ...TWO_ASKS,
      "keyboard-inbox-answering-inbox",
      "keyboard-inbox-answering-asks-waiting-count",
      "keyboard-inbox-answering-agent-states",
    ],
  },
  {
    file: FILE,
    title: "Escape from a pointer-opened bulk picker goes to the list, not a stale row @pr",
    state: "keyboard-inbox",
    entries: PLAIN,
  },
  {
    file: FILE,
    title:
      "l focuses the pane and Escape returns from it where the pane draws the question as a card @pr",
    state: "keyboard-inbox-pane",
    entries: PANE,
  },
  {
    file: FILE,
    title: "l moves no focus below 1280 px, where the Inbox draws no reading pane @pr",
    state: "keyboard-inbox-pane",
    entries: PANE,
  },
  {
    file: FILE,
    title: "l moves no focus with an empty list, where no row is selected @pr",
    state: "keyboard-inbox-empty",
    entries: [...SHELL, "smoke-inbox", "smoke-projects", "smoke-asks-waiting-count"],
  },
  {
    file: FILE,
    title: "j from inside the reading pane leaves the focus on a row, not on the body @pr",
    state: "keyboard-inbox-pane",
    entries: PANE,
  },
  {
    file: FILE,
    title: "? lists l for the reading pane and f for the search box under Inbox alone @pr",
    state: "keyboard-inbox",
    entries: PLAIN,
  },
];
