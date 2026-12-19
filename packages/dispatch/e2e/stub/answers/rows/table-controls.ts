/** Row entry lists for `e2e/table-controls.stub.e2e.ts`.
 *
 *  No row sends a write. Each row over the eight pages is served every page's reads, whichever of
 *  them it opens: the pages a narrowing, a selection or a pointer reaches read at times of their
 *  own (the search bar's full tier after its keyword tier, an artifact's text under the pointer),
 *  so the rows share one list, which holds every read any of them may make. An entry that names
 *  no query answers its route with any query, so each entry that names one comes before it: the
 *  Inbox narrowed to CORE before the Inbox, the priorities' summary before the priorities table.
 *  The shell's reads are the smoke family's, and the empty architecture sources and the empty
 *  subscribers of `CORE-1` to `CORE-3` are the theme, inbox-grouping and keyboard-inbox families',
 *  which name no id of a state. */
import type { RowSpec } from "../types";

const FILE = "table-controls.stub.e2e.ts";

/** Every page's reads over the `table-controls` state. */
const PAGES = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "smoke-me-agents-state",
  "smoke-agents",
  "smoke-me-state",
  "theme-architecture-sources",
  "table-controls-replies-count",
  "table-controls-asks-waiting-count",
  "table-controls-agent-states",
  "table-controls-project-asks-waiting-count",
  "table-controls-agent-states-2",
  "table-controls-replies-inbox",
  "table-controls-projects",
  "table-controls-priorities-summary",
  "table-controls-priorities",
  "table-controls-priority-history",
  "table-controls-project-inbox",
  "table-controls-inbox",
  "theme-issue-subscribers",
  "inbox-grouping-steady-subscribers",
  "keyboard-inbox-third-subscribers",
  "table-controls-core-4-subscribers",
  "table-controls-core-5-subscribers",
  "table-controls-core-6-subscribers",
  "table-controls-project-issues",
  "table-controls-project-open-issues",
  "table-controls-both-labels-issues",
  "table-controls-priority-issues-page",
  "table-controls-priority-issues",
  "table-controls-loose-issues-page",
  "table-controls-loose-issues",
  "table-controls-parked-issues",
  "table-controls-issue",
  "table-controls-issue-artifacts",
  "table-controls-issue-asks",
  "table-controls-ask",
  "table-controls-core-2-ask",
  "table-controls-ask-reads",
  "table-controls-issue-comments",
  "table-controls-issue-replies",
  "table-controls-issue-references",
  "table-controls-issue-summary",
  "table-controls-plan-text",
  "table-controls-notes-text",
  "table-controls-budget-text",
  "table-controls-core-1-spec-text",
  ...["plain", "todo", "project", "author", "since"].flatMap((narrowing) => [
    `table-controls-search-${narrowing}-keywords`,
    `table-controls-search-${narrowing}`,
  ]),
];

/** What the phone Inbox reads in the shell, with no sidebar. */
const PHONE_SHELL = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "smoke-me-agents-state",
  "smoke-priorities-summary",
  "smoke-agents",
];

const pagesRow = (title: string): RowSpec => ({
  file: FILE,
  title,
  state: "table-controls",
  entries: PAGES,
});

export const tableControlsRows: readonly RowSpec[] = [
  pagesRow("each page draws every shared control its design gives it, and no other @pr"),
  pagesRow(
    "one search box and chip across the Inbox and the Board, one bar trigger across the Board and the List, and the List's compact row behaving alike @pr"
  ),
  pagesRow(
    "each page's pager, selection bar and column filters take the size the page passes: compact on the List, comfortable on the Inbox @pr"
  ),
  pagesRow(
    "the Inbox is rows with their marks and no table, and opening one opens the reading pane at its own width @pr"
  ),
  pagesRow(
    "k-one-row: each page on the bar's slots draws one bar of one line above its list or table, its search box first or in the Inbox's header line, its placeholder whole @phone @pr"
  ),
  pagesRow(
    "k-bar: each page on the bar's slots draws its design's controls and no other, quiet at rest, with its trigger's count, its chips and its panel's list @phone @pr"
  ),
  pagesRow(
    "k-no-growth: no narrowing, panel, display menu or selection moves the first row of a page on the bar's slots, in the layout its bar's width gives @phone @pr"
  ),
  {
    file: FILE,
    title:
      "k-one-row: the phone Inbox keeps its list bar, reading strip and selection to one line @phone @phone-only @pr",
    state: "table-controls-phone-list",
    // The open question's card reads its issue, its thread and its subscribers.
    entries: [
      ...PHONE_SHELL,
      "table-controls-phone-list-replies-count",
      "table-controls-phone-list-asks-waiting-count",
      "table-controls-phone-list-agent-states",
      "table-controls-phone-list-agent-states-2",
      "table-controls-phone-list-replies-inbox",
      "table-controls-phone-list-inbox",
      "table-controls-phone-list-issue",
      "table-controls-phone-list-comments",
      "table-controls-phone-list-issue-replies",
      "theme-issue-subscribers",
    ],
  },
  {
    file: FILE,
    title:
      "k-bar: the phone Inbox lists its controls in Options and badges three narrowings @phone @phone-only @pr",
    state: "table-controls-phone-options",
    entries: [
      ...PHONE_SHELL,
      "table-controls-phone-options-replies-count",
      "table-controls-phone-options-asks-waiting-count",
      "table-controls-phone-options-agent-states",
      "table-controls-phone-options-agent-states-2",
      "table-controls-phone-options-replies-inbox",
      "table-controls-phone-options-inbox",
    ],
  },
];
