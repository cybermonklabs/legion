/** Row entry lists for `e2e/inbox-drawer.stub.e2e.ts`.
 *
 *  The issue rows open `CORE-1` on its Spec tab, whose spec read mark the page sends once it
 *  draws the spec. Neither row claims anything of that mark, so each leaves it unanswered, as
 *  threads-order leaves its thread's mark, and no row sends a write the fixture answers. The
 *  phone draws no sidebar, so its row reads neither the pinned issues nor the priorities. The
 *  shortcut row opens the drawer over the Agents page and ends on the Inbox page, neither of
 *  which reads the issue. Every row's other entries are the shell's, the project's and the
 *  issue's id-free reads of the smoke, theme and polish families, but the issue's Decisions read,
 *  which lists its question. */
import type { RowSpec } from "../types";

const FILE = "inbox-drawer.stub.e2e.ts";

/** The shell's reads on every page, at a phone's width too. */
const SHELL = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "smoke-me-replies-inbox",
  "smoke-agents",
  "theme-projects",
];

/** The sidebar's reads, which only a desktop width draws. */
const SIDEBAR = ["smoke-pinned-issues", "smoke-priorities-summary"];

/** The issue's page on its Spec tab, the drawer's card over it with its asking session's state,
 *  and the asks part of the Inbox number. */
const ISSUE_PAGE = [
  "smoke-me-state",
  "theme-architecture-sources",
  "theme-issue-subscribers",
  "inbox-drawer-issue-decisions",
  "polish-issue-comments",
  "inbox-drawer-inbox",
  "inbox-drawer-issue",
  "inbox-drawer-issue-asks",
  "inbox-drawer-ask",
  "inbox-drawer-issue-coverage",
  "inbox-drawer-artifact",
  "inbox-drawer-artifact-blocks",
  "inbox-drawer-artifact-text",
  "inbox-drawer-document-read",
  "inbox-drawer-asks-waiting-count",
  "inbox-drawer-agent-states",
];

export const inboxDrawerRows: readonly RowSpec[] = [
  {
    file: FILE,
    title:
      "over an issue page the drawer opens from the header, keeps its page, and Escape returns focus to the button @pr",
    state: "inbox-drawer",
    entries: [...SHELL, ...SIDEBAR, ...ISSUE_PAGE],
    unanswered: ["PUT /api/v1/me/documents/{id}/read"],
  },
  {
    file: FILE,
    title:
      "on a phone the inbox drawer opens from the compact top bar and covers the screen @phone @phone-only @pr",
    state: "inbox-drawer",
    entries: [...SHELL, ...ISSUE_PAGE],
    unanswered: ["PUT /api/v1/me/documents/{id}/read"],
  },
  {
    file: FILE,
    title:
      "`i` toggles the drawer, is listed in ?, and is not offered on the Inbox page itself @pr",
    state: "inbox-drawer-shortcut",
    entries: [
      ...SHELL,
      ...SIDEBAR,
      "theme-issue-subscribers",
      "inbox-drawer-shortcut-inbox",
      "inbox-drawer-shortcut-asks-waiting-count",
      "inbox-drawer-shortcut-agent-states",
      "inbox-drawer-shortcut-session-ask-counts",
    ],
  },
];
