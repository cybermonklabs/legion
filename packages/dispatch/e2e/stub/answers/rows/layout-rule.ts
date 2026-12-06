/** The layout sweep's row lists, composed by route group. Issue tabs reuse the header family's
 *  reads, and the document tabs also serve the Yjs document whose contents the layout measures.
 *  The stress state already holds the issue's head and the spec's shown version as read, so the
 *  Conversation and Spec send no mark on any of the sweep's later loads (plan section 6). */
import type { RowSpec } from "../types";
import { LAYOUT_STRESS_ISSUE_PAGE, LAYOUT_STRESS_ISSUE_TABS } from "./issue-header-layout";

const SHELL = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "layout-stress-agents",
  "layout-stress-inbox",
  "layout-stress-latest-reply",
  "layout-stress-me-agents-state",
  "layout-stress-priorities-summary",
  "layout-stress-projects",
];

const AGENT_VIEWS: readonly (readonly [string, readonly string[]])[] = [
  ["agent-workspace", []],
  ["agent-live", ["layout-rule-agent-live-messages", "layout-rule-agent-live"]],
  [
    "agent-artifact",
    [
      "layout-rule-agent-picture",
      "layout-rule-agent-picture-version",
      "layout-rule-agent-picture-references",
    ],
  ],
];

const ISSUE_READS = [...LAYOUT_STRESS_ISSUE_PAGE, ...LAYOUT_STRESS_ISSUE_TABS];

const ISSUE_ROUTES = [
  "issue-activity",
  "issue-artifacts",
  "issue-conversation",
  "issue-dashboard",
  "issue-decisions",
];

/** The requirements, Spec, Plan and Verification panels measure the live document, not just its
 *  HTTP preview. The requirements artifact also reads its document-level reference graph. */
const DOCUMENT_ROUTES = [
  ["issue-artifact", "requirements"],
  ["issue-spec", "spec"],
  ["issue-plan", "plan"],
  ["issue-verification", "verification"],
] as const;

function row(route: string, entries: readonly string[], state = "layout-stress"): RowSpec {
  return {
    file: "layout-rule.stub.e2e.ts",
    title: `${route} breaks no layout rule from 360 to 1920 px @pr`,
    state,
    entries,
  };
}

function issueRow(route: string, extra: readonly string[] = []): RowSpec {
  return row(route, [...ISSUE_READS, ...extra]);
}

export const layoutRuleRows: readonly RowSpec[] = [
  ...AGENT_VIEWS.map(([route, extra]) => row(route, [...SHELL, ...extra])),
  row("broadcasts", [...SHELL, "layout-rule-broadcasts"]),
  row(
    "broadcast",
    [
      ...SHELL.filter((id) => id !== "layout-stress-me-agents-state"),
      "layout-rule-broadcast",
      "layout-rule-broadcast-agents-read",
    ],
    "layout-rule-broadcast-read"
  ),
  ...ISSUE_ROUTES.map((route) => issueRow(route)),
  issueRow("issue-children", ["layout-rule-first-child"]),
  ...DOCUMENT_ROUTES.map(([route, doc]) =>
    issueRow(route, [
      `layout-rule-${doc}-doc`,
      ...(doc === "requirements"
        ? [
            "layout-rule-requirements",
            "layout-rule-requirements-blocks",
            "layout-rule-requirements-text",
            "layout-rule-requirements-references",
          ]
        : []),
    ])
  ),
];
