/** Row entry lists for `e2e/keyboard-palette.stub.e2e.ts`.
 *
 *  Every row that opens an issue's Spec tab leaves the spec's read mark, which that tab sends once
 *  it has read the version it shows, unanswered, as the base aborted it: none claims anything of
 *  that mark, and none but one opens the same spec twice. That one, the Shift+S row, which reloads
 *  Panel toggles, is served the state in which the reader already holds the mark,
 *  so its page sends none. The two rows that end on an issue's Conversation leave its read mark,
 *  which a dwell may send after the row has read its address, unanswered too. The failed search's
 *  row is served the server's own 500 of a state whose results read fails beside the issue of
 *  `keyboard-palette` it opens; no row of the file has a write answered, so a row may take entries
 *  of two states (inventory test row 8).
 *
 *  An entry that names no query answers a read of its route with any, so on a project page the
 *  entry of the project's Inbox comes before the reader's. The shell's reads, the project's empty
 *  Inbox, the one project, the empty architecture sources and the empty lists of `CORE-1` are the
 *  smoke, keyboard, theme, layout, strikethrough and polish families' entries. */
import { emptySpecPageIds } from "../inventory/empty-spec-page";
import type { RowSpec } from "../types";

const FILE = "keyboard-palette.stub.e2e.ts";

/** What every page reads in the shell at 1024 px and wider; the sidebar's pinned issues and
 *  priorities only from 1280. */
const SHELL = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "smoke-priorities-summary",
  "smoke-me-state",
];

/** The shell on an issue's page of `keyboard-palette`, where no ask waits on the reader. */
const ISSUE_PAGE = [
  ...SHELL,
  "smoke-asks-waiting-count",
  "smoke-inbox",
  "keyboard-palette-projects",
  "theme-architecture-sources",
];

/** The empty asks, comments, decisions and subscribers of `CORE-1`. */
const CORE_1_LISTS = [
  "strikethrough-issue-asks",
  "polish-issue-comments",
  "strikethrough-issue-decisions",
  "theme-issue-subscribers",
];

/** The Spec tab of the issue of `keyboard-palette` named `prefix`, with its empty lists. */
const specTab = (prefix: string) => emptySpecPageIds(`keyboard-palette-${prefix}`, true);

/** What `OPS` reads once the bar has picked it: its issues, its Inbox, its sources and its count
 *  of asks waiting on the reader. */
const OPS_PAGE = [
  "keyboard-palette-ops-inbox",
  "keyboard-palette-ops-issues",
  "keyboard-palette-ops-architecture-sources",
  "keyboard-palette-ops-project-asks-waiting-count",
];

/** The shell on a page of a project of one issue: the board, the list and the architecture rows. */
const PROJECT_PAGE = [
  "keyboard-board-project-inbox",
  ...SHELL,
  "smoke-asks-waiting-count",
  "smoke-inbox",
  "layout-projects",
];

/** The Inbox of the one question, which waits on the reader, the state of the session that asked
 *  it, and the subscribers the reading column's card reads. */
const INBOX_PAGE = [
  ...SHELL,
  "keyboard-palette-inbox-asks-waiting-count",
  "smoke-me-replies-inbox",
  "smoke-agents",
  "theme-projects",
  "keyboard-palette-inbox",
  "keyboard-palette-inbox-agent-states",
  "theme-issue-subscribers",
];

const SPEC_READ_MARK = "PUT /api/v1/me/documents/{id}/read" as const;

export const keyboardPaletteRows: readonly RowSpec[] = [
  {
    file: FILE,
    title: "a failed palette search keeps its Retry action @pr",
    state: "keyboard-palette",
    entries: [
      ...ISSUE_PAGE,
      ...specTab("failed-search"),
      "keyboard-palette-search-fault-keywords",
      "keyboard-palette-search-fault-whole",
    ],
    unanswered: [SPEC_READ_MARK],
  },
  {
    file: FILE,
    title:
      "g d opens the route's project Documents, from an issue key or a project path, and g p picks a project @pr",
    state: "keyboard-palette",
    entries: [
      "keyboard-board-project-inbox",
      "keyboard-palette-core-project-asks-waiting-count",
      ...OPS_PAGE,
      ...ISSUE_PAGE,
      ...specTab("documents"),
      "keyboard-palette-core-documents",
      "keyboard-palette-ops-documents",
      "keyboard-palette-operations-keywords",
      "keyboard-palette-operations-whole",
    ],
    unanswered: [SPEC_READ_MARK],
  },
  {
    file: FILE,
    title:
      "Shift+S and Shift+M toggle the sidebar and the margin, and the choice survives a reload @pr",
    state: "keyboard-palette",
    entries: [...ISSUE_PAGE, ...specTab("panels"), "keyboard-palette-panels-references"],
  },
  {
    file: FILE,
    title: "the rail's Search control shows the same actions as the keyboard palette @pr",
    state: "keyboard-palette",
    entries: [...ISSUE_PAGE, ...specTab("rail-search")],
    unanswered: [SPEC_READ_MARK],
  },
  {
    file: FILE,
    title:
      "a focus-dependent row is offered, survives filtering, and runs on the row that opened the palette @pr",
    state: "keyboard-palette-inbox",
    entries: [
      ...INBOX_PAGE,
      "keyboard-palette-inbox-open-the-row-keywords",
      "keyboard-palette-inbox-open-the-row-whole",
      "theme-architecture-sources",
      "keyboard-palette-inbox-issue",
      "keyboard-palette-inbox-issue-asks",
      "keyboard-palette-inbox-issue-ask-threads",
      "keyboard-palette-inbox-ask",
      "keyboard-palette-inbox-issue-events-first",
      "keyboard-palette-inbox-issue-events-head",
      "polish-issue-comments-page",
      "polish-issue-comments",
      "theme-issue-handoffs",
      "theme-issue-messages",
    ],
    unanswered: ["PUT /api/v1/me/issues/{key}/state"],
  },
  {
    file: FILE,
    title: "a board card's row runs on the card that opened the palette @pr",
    state: "keyboard-palette-board",
    entries: [
      ...PROJECT_PAGE,
      "theme-architecture-sources",
      "keyboard-palette-board-issues",
      "keyboard-palette-board-open-issues",
      "keyboard-palette-board-project-asks-waiting-count",
      ...emptySpecPageIds("keyboard-palette-board", false),
      ...CORE_1_LISTS,
    ],
    unanswered: [SPEC_READ_MARK],
  },
  {
    file: FILE,
    title: "a fresh open starts on an empty query, so it lists the new page's actions @pr",
    state: "keyboard-palette",
    entries: [
      "keyboard-board-project-inbox",
      "keyboard-palette-core-project-asks-waiting-count",
      ...ISSUE_PAGE,
      "keyboard-palette-issues",
      "keyboard-palette-astrolabe-keywords",
      "keyboard-palette-astrolabe-whole",
      ...emptySpecPageIds("keyboard-palette-astrolabe", false),
      ...CORE_1_LISTS,
    ],
    unanswered: [SPEC_READ_MARK],
  },
  {
    file: FILE,
    title:
      "a List row's own row runs on the row that opened the palette, and its movement keys are no rows @pr",
    state: "keyboard-palette-list",
    entries: [
      ...PROJECT_PAGE,
      "theme-architecture-sources",
      "keyboard-palette-list-open-issues",
      "keyboard-palette-list-project-asks-waiting-count",
      ...emptySpecPageIds("keyboard-palette-list", false),
      ...CORE_1_LISTS,
    ],
    unanswered: [SPEC_READ_MARK],
  },
  {
    file: FILE,
    title: "the Inbox offers the selection's snooze but not the keys that mark and clear it @pr",
    state: "keyboard-palette-inbox",
    entries: INBOX_PAGE,
  },
  {
    file: FILE,
    title:
      "below xl the margin is the route's own sheet, so Shift+M and its row change nothing @pr",
    state: "keyboard-palette",
    entries: [...ISSUE_PAGE, ...specTab("compact-margin")],
    unanswered: [SPEC_READ_MARK],
  },
  {
    file: FILE,
    title:
      "the Architecture tab offers its focused component's Open row, and not its movement keys @pr",
    state: "keyboard-palette-architecture",
    entries: [
      ...PROJECT_PAGE,
      "keyboard-palette-architecture-tree",
      "keyboard-palette-architecture-sources",
      "keyboard-palette-architecture-project-asks-waiting-count",
    ],
  },
  {
    file: FILE,
    title:
      "Keyboard shortcuts is a row that opens its own dialog, and a project is a row of the bar itself @pr",
    state: "keyboard-palette",
    entries: [
      ...OPS_PAGE,
      ...ISSUE_PAGE,
      ...specTab("openers"),
      "keyboard-palette-operations-keywords",
      "keyboard-palette-operations-whole",
    ],
    unanswered: [SPEC_READ_MARK],
  },
  {
    file: FILE,
    title:
      "the arrows keep the highlighted row in view when the list is longer than the palette @pr",
    state: "keyboard-palette",
    entries: [...ISSUE_PAGE, ...specTab("long-list")],
    unanswered: [SPEC_READ_MARK],
  },
  {
    file: FILE,
    title:
      "a nested Architecture level offers Up one level, and not the keys that move into children @pr",
    state: "keyboard-palette-nested-architecture",
    entries: [
      ...PROJECT_PAGE,
      "keyboard-palette-nested-architecture-tree",
      "keyboard-palette-nested-architecture-sources",
      "keyboard-palette-nested-architecture-project-asks-waiting-count",
    ],
  },
  {
    file: FILE,
    title: "on a short window the palette fits the screen and each highlighted row shows whole @pr",
    state: "keyboard-palette",
    entries: [...ISSUE_PAGE, ...specTab("short-window")],
    unanswered: [SPEC_READ_MARK],
  },
  {
    file: FILE,
    title: "a window that shrinks under an open palette keeps the highlighted row in view @pr",
    state: "keyboard-palette",
    entries: [...ISSUE_PAGE, ...specTab("shrinking-window")],
    unanswered: [SPEC_READ_MARK],
  },
];
