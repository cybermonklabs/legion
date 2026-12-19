/** Row entry lists for `e2e/keyboard-issue.stub.e2e.ts`, one state for each seed of the file.
 *
 *  The two rows that open an issue's Spec tab leave the spec's read mark, which that tab sends once
 *  it has read the version it shows, unanswered, as the base aborted it: neither claims anything of
 *  that mark, and neither opens the same spec twice. The shell's reads, the one project, its empty
 *  Inbox and architecture sources, and the empty lists of `CORE-1` are the smoke, layout, keyboard,
 *  theme, strikethrough and polish families' entries, which name no id of a state. */
import { emptySpecPageIds } from "../inventory/empty-spec-page";
import type { RowSpec } from "../types";

const FILE = "keyboard-issue.stub.e2e.ts";

/** What every page reads in the shell at 1280 px. */
const SHELL = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "smoke-asks-waiting-count",
  "smoke-priorities-summary",
  "smoke-me-state",
  "layout-projects",
  "theme-architecture-sources",
];

/** The shell beside a project page, whose Inbox read names the project: that entry comes before
 *  the reader's, since an entry that names no query answers a read of its route with any. */
const PROJECT_PAGE = ["keyboard-board-project-inbox", ...SHELL, "smoke-inbox"];

/** The empty asks, comments, decisions and subscribers of `CORE-1`. */
const CORE_1_LISTS = [
  "strikethrough-issue-asks",
  "polish-issue-comments",
  "strikethrough-issue-decisions",
  "theme-issue-subscribers",
];

const SPEC_READ_MARK = "PUT /api/v1/me/documents/{id}/read" as const;

export const keyboardIssueRows: readonly RowSpec[] = [
  {
    file: FILE,
    title: "the project List view roves with j/k and opens the focused row with Enter and o @pr",
    state: "keyboard-issue-list",
    entries: [
      ...PROJECT_PAGE,
      "keyboard-issue-list-issues",
      "keyboard-issue-list-project-asks-waiting-count",
      ...emptySpecPageIds("keyboard-issue-list-alpha", false),
      ...CORE_1_LISTS,
      ...emptySpecPageIds("keyboard-issue-list-bravo", true),
    ],
    unanswered: [SPEC_READ_MARK],
  },
  {
    file: FILE,
    title:
      "j and k cross a collapsed band instead of dead-ending in it, and reach its rows once it opens @pr",
    state: "keyboard-issue-bands",
    entries: [
      ...PROJECT_PAGE,
      "keyboard-issue-bands-issues",
      "keyboard-issue-bands-open-issues",
      "keyboard-issue-bands-project-asks-waiting-count",
    ],
  },
  {
    file: FILE,
    title:
      "a closed issue greys the shortcuts its header disables, and keeps the ones it does not @pr",
    state: "keyboard-issue-closed",
    entries: [
      ...SHELL,
      "smoke-inbox",
      ...emptySpecPageIds("keyboard-issue-closed", false),
      ...CORE_1_LISTS,
    ],
    unanswered: [SPEC_READ_MARK],
  },
  {
    file: FILE,
    title:
      "with every band collapsed j and k do nothing and ? greys them, and opening one restores both @pr",
    state: "keyboard-issue-collapsed",
    entries: [
      ...PROJECT_PAGE,
      "keyboard-issue-collapsed-open-issues",
      "keyboard-issue-collapsed-project-asks-waiting-count",
    ],
  },
  {
    file: FILE,
    title:
      "the Board lists its own roving keys once: the List's are not registered while it shows @pr",
    state: "keyboard-issue-board",
    entries: [
      ...PROJECT_PAGE,
      "keyboard-issue-board-issues",
      "keyboard-issue-board-open-issues",
      "keyboard-issue-board-project-asks-waiting-count",
    ],
  },
];
