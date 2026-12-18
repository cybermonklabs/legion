/** Row entry lists for `e2e/issue-header-layout.stub.e2e.ts`: today's issue page on the stress
 *  issue, at 360 and 1280 px. Both rows open its Conversation, whose header links every pull
 *  request of the issue and its children, so each is served every pull request's reads; the tabs
 *  row also opens each of the eleven tabs.
 *
 *  The pages send no write: the state makes the issue's read mark at its head, so the
 *  Conversation's dwell sends none, and the review corpus marks the spec read at its one version,
 *  so the Spec tab sends none. */
import { layoutStressPullEntryIds } from "../inventory/layout-stress-github";
import type { RowSpec } from "../types";

const FILE = "issue-header-layout.stub.e2e.ts";

/** What any page of the stress state may read beside its own: the asks part of the sidebar's
 *  Inbox number, each session's ask counts, which the Agents page, a machine's page and the Peek
 *  drawer draw, and every set of sessions that a page of the three families names to the agent
 *  registry. A page names each session as the data that draws it lands, so which sets a row sends
 *  depends on the run; every row is served every set. */
export const LAYOUT_STRESS_EVERY_PAGE: readonly string[] = [
  "layout-stress-asks-waiting-count",
  "layout-stress-session-ask-counts",
  "layout-stress-agent-states",
  "layout-stress-agent-states-2",
  "layout-stress-agent-states-3",
  "layout-stress-agent-states-4",
  "layout-stress-agent-states-5",
  "layout-stress-agent-states-6",
  "layout-stress-agent-states-7",
  "layout-stress-agent-states-8",
  "layout-stress-agent-states-9",
  "layout-stress-agent-states-10",
  "layout-stress-agent-states-11",
  "layout-stress-agent-states-12",
];

/** What the issue page reads on its Conversation, with the shell around it. The margin's card of
 *  the spec's open question reads that ask through the read of several records, and Plan and
 *  Verification their link titles' issue with it (`layout-stress-issue-reads`). */
export const LAYOUT_STRESS_ISSUE_PAGE: readonly string[] = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "layout-stress-agents",
  "layout-stress-projects",
  "layout-stress-priorities-summary",
  "layout-stress-priorities",
  "layout-stress-me-agents-state",
  "layout-stress-me-state",
  "layout-stress-latest-reply",
  "layout-stress-architecture-sources",
  "layout-stress-inbox",
  "layout-stress-issue",
  "layout-stress-issue-legion",
  "layout-stress-issue-ask",
  "layout-stress-issue-asks",
  "layout-stress-issue-ask-threads",
  "layout-stress-issue-reads",
  "layout-stress-issue-spec-questions",
  "layout-stress-issue-spec-text-with-blocks",
  "layout-stress-issue-table-questions",
  "layout-stress-issue-events-after-head",
  "layout-stress-issue-events-head",
  "layout-stress-issue-decision-comments",
  "layout-stress-issue-comments-page",
  "layout-stress-issue-comments",
  "layout-stress-issue-handoffs",
  "layout-stress-issue-messages",
  "layout-stress-issue-subscribers",
  "layout-stress-issue-replies",
  ...layoutStressPullEntryIds,
  ...LAYOUT_STRESS_EVERY_PAGE,
];

/** What the other ten tabs read beside it. */
export const LAYOUT_STRESS_ISSUE_TABS: readonly string[] = [
  "layout-stress-issue-spec",
  "layout-stress-issue-spec-blocks",
  "layout-stress-issue-spec-text",
  "layout-stress-issue-spec-read",
  "layout-stress-issue-spec-parts",
  "layout-stress-issue-spec-intro",
  "layout-stress-issue-spec-intro-target",
  "layout-stress-issue-plan",
  "layout-stress-issue-plan-blocks",
  "layout-stress-issue-plan-text",
  "layout-stress-issue-task-t0",
  "layout-stress-issue-task-t1",
  "layout-stress-issue-verification",
  "layout-stress-issue-verification-blocks",
  "layout-stress-issue-verification-text",
  "layout-stress-issue-requirement-r1",
  "layout-stress-issue-requirement-r2",
  "layout-stress-issue-targets",
  "layout-stress-issue-artifacts",
  "layout-stress-issue-summary",
  "layout-stress-issue-open-asks",
  "layout-stress-issue-decisions",
  "layout-stress-issue-results",
  "layout-stress-issue-steps",
  "layout-stress-issue-coverage",
  "layout-stress-issue-map",
  "layout-stress-issue-collaborators",
  "layout-stress-issue-unread-replies",
  "layout-stress-issue-references",
  "layout-stress-issue-events",
];

export const issueHeaderLayoutRows: readonly RowSpec[] = [
  {
    file: FILE,
    title:
      "today's issue header below its title, with Details closed, is at most 360 px tall at 1280 px and 560 at 360 @pr",
    state: "layout-stress",
    entries: LAYOUT_STRESS_ISSUE_PAGE,
  },
  {
    file: FILE,
    title:
      "every issue tab lies inside the tab list and the viewport, and opens its panel, at 360 and 1280 px @pr",
    state: "layout-stress",
    entries: [...LAYOUT_STRESS_ISSUE_PAGE, ...LAYOUT_STRESS_ISSUE_TABS],
  },
];
