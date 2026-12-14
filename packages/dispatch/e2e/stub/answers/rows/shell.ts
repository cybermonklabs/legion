/** Row entry lists for `e2e/shell.stub.e2e.ts`.
 *
 *  The app's reads on every page are the smoke family's entries. A row whose page is stopped before
 *  it reads anything (an entry chunk that never loads, a browser that is offline) is served none:
 *  its list is empty, which says that, and fails the row if the page asks for an answer anyway.
 *  The last row sends one write, the spec's read mark, when it opens the issue that has a margin,
 *  so its list takes its other entries from `shell` and from entries that name no id of any state. */
import type { RowSpec } from "../types";

const FILE = "shell.stub.e2e.ts";

/** The shell's Inbox reads, shared by eight of the eleven row entry lists. */
const INBOX_PAGE = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-inbox",
  "smoke-pinned-issues",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "smoke-asks-waiting-count",
  "smoke-me-replies-inbox",
  "smoke-priorities-summary",
  "shell-projects",
];

/** What the page of an issue whose page chunk never downloads still reads. */
const ISSUE_PAGE = [
  ...INBOX_PAGE,
  "smoke-me-state",
  "shell-unreachable-issue",
  "nav-issue-asks",
  "polish-issue-comments",
];

export const shellRows: readonly RowSpec[] = [
  {
    file: FILE,
    title:
      "a page stops on Couldn't reach Dispatch. while whoami answers EVENT_HEAD_READ_FAILED @pr",
    state: "shell-whoami-fault",
    entries: ["shell-whoami-event-head-read-failed"],
  },
  {
    file: FILE,
    title:
      "a page chunk that fails on every load reloads three times and then shows the failed download @pr",
    state: "shell",
    entries: ISSUE_PAGE,
  },
  {
    file: FILE,
    title: "a page whose entry chunk is missing once reloads and renders the app @pr",
    state: "shell",
    entries: INBOX_PAGE,
  },
  {
    file: FILE,
    title: "a page whose entry chunk is missing on every load reloads three times and stops @pr",
    state: "shell",
    entries: [],
  },
  {
    file: FILE,
    title: "a missing entry chunk after a page chunk spent the tab's reloads stays @pr",
    state: "shell",
    entries: ISSUE_PAGE,
  },
  {
    file: FILE,
    title: "an entry chunk's reloads and a page chunk's share the tab's three @pr",
    state: "shell",
    entries: INBOX_PAGE,
  },
  {
    file: FILE,
    title: "a page whose main stylesheet fails once reloads and renders styled @pr",
    state: "shell",
    entries: INBOX_PAGE,
  },
  {
    file: FILE,
    title: "a page whose entry chunk fails while the browser is offline does not reload @pr",
    state: "shell",
    entries: [],
  },
  {
    file: FILE,
    title:
      "a script from another origin that fails under an /assets/ path leaves the page alone @pr",
    state: "shell",
    entries: INBOX_PAGE,
  },
  {
    file: FILE,
    title:
      "the sidebar scrolls, so Sign out is reachable with a navigation taller than the viewport @pr",
    state: "shell",
    entries: INBOX_PAGE,
  },
  {
    file: FILE,
    title: "a route with no margin reserves no gutter for a margin rail @pr",
    state: "shell",
    entries: [
      ...INBOX_PAGE,
      "smoke-me-state",
      "theme-architecture-sources",
      "shell-margin-issue",
      "shell-margin-issue-asks",
      "shell-margin-issue-comments",
      "shell-margin-issue-coverage",
      "shell-margin-issue-decisions",
      "shell-margin-issue-subscribers",
      "shell-margin-artifact",
      "shell-margin-artifact-blocks",
      "shell-margin-artifact-text",
      "shell-margin-document-read",
      "shell-margin-document-read-mark",
    ],
  },
];
