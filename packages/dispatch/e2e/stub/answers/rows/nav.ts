/** Row entry lists for `e2e/nav.stub.e2e.ts`.
 *
 *  The first row sends one write, the spec's read mark, so its list takes its other entries from
 *  `nav` and from entries that name no id of any state (the smoke, theme, polish and
 *  strikethrough ones). The page does not read the mark again: after the write it stays in the
 *  app, then reloads on the Children tab, which shows no spec. The Children tab may also read the
 *  issue's map, as soon as the map's chunk loads, so the row is served it. The row also opens the
 *  Conversation tab, whose dwell may send the issue's read mark; the row claims nothing of that
 *  mark, so it leaves it unanswered: the fixture aborts it and fails nothing (`unanswered`). */
import type { RowSpec } from "../types";

const FILE = "nav.stub.e2e.ts";

export const navRows: readonly RowSpec[] = [
  {
    file: FILE,
    title:
      "issue tabs are URL-driven and keyboard-navigable, and titles follow direct issue routes @pr",
    state: "nav",
    entries: [
      "smoke-whoami",
      "smoke-credential-requests",
      "smoke-pinned-issues",
      "smoke-inbox",
      "smoke-me-agents-state",
      "smoke-me-replies-count",
      "smoke-asks-waiting-count",
      "smoke-priorities-summary",
      "smoke-agents",
      "smoke-me-state",
      "theme-architecture-sources",
      "strikethrough-issue-decisions",
      "theme-issue-handoffs",
      "theme-issue-messages",
      "theme-issue-subscribers",
      "polish-issue-comments-page",
      "polish-issue-comments",
      "nav-projects",
      "nav-issue",
      "nav-issue-missing",
      "nav-missing-issue-asks",
      "nav-missing-issue-comments",
      "nav-issue-asks",
      "nav-issue-ask-threads",
      "nav-issue-coverage",
      "nav-issue-map",
      "nav-issue-events-first",
      "nav-issue-events-head",
      "nav-issue-events-activity",
      "nav-issue-events",
      "nav-issue-collaborators",
      "nav-artifact",
      "nav-artifact-blocks",
      "nav-artifact-text",
      "nav-document-read",
      "nav-document-read-mark",
    ],
    unanswered: ["PUT /api/v1/me/issues/{key}/state"],
  },
  {
    file: FILE,
    title:
      "the rail's New issue button opens the create dialog, preselecting the page's project @pr",
    state: "nav",
    entries: [
      "smoke-whoami",
      "smoke-credential-requests",
      "smoke-pinned-issues",
      "keyboard-board-project-inbox",
      "smoke-inbox",
      "smoke-me-agents-state",
      "smoke-me-replies-count",
      "smoke-asks-waiting-count",
      "smoke-priorities-summary",
      "smoke-me-state",
      "theme-architecture-sources",
      "nav-projects",
      "nav-project-issues",
      "nav-project-asks-waiting-count",
    ],
  },
  {
    file: FILE,
    title:
      "the Inbox count is the same badge in the phone top bar and the drawer @phone @phone-only @pr",
    state: "nav-badge",
    entries: [
      "smoke-whoami",
      "smoke-credential-requests",
      "smoke-pinned-issues",
      "smoke-me-agents-state",
      "smoke-me-replies-count",
      "smoke-me-replies-inbox",
      "smoke-priorities-summary",
      "smoke-agents",
      "theme-projects",
      "nav-badge-inbox",
      "nav-badge-asks-waiting-count",
      "nav-badge-agent-states",
    ],
  },
];
