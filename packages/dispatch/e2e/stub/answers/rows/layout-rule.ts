/** The layout sweep's row lists, composed by route group. Issue tabs reuse the header family's
 *  reads, and the document tabs also serve the Yjs document whose contents the layout measures.
 *  The stress state already holds the issue's head and the spec's shown version as read, so the
 *  Conversation and Spec send no mark on any of the sweep's later loads. */
import { layoutRuleTitle } from "../../../layout-check";
import { layoutRoutes } from "../../../layout-routes";
import type { RowSpec } from "../types";
import {
  LAYOUT_STRESS_EVERY_PAGE,
  LAYOUT_STRESS_ISSUE_PAGE,
  LAYOUT_STRESS_ISSUE_TABS,
} from "./issue-header-layout";

const SHELL = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "layout-stress-agents",
  "layout-stress-project-inbox",
  "layout-stress-inbox",
  "layout-stress-latest-reply",
  "layout-stress-me-agents-state",
  "layout-stress-priorities-summary",
  "layout-stress-projects",
  ...LAYOUT_STRESS_EVERY_PAGE,
];

const AGENT_VIEWS: readonly (readonly [string, readonly string[]])[] = [
  ["agent-workspace", []],
  [
    "agent-live",
    [
      "layout-rule-agent-live-messages",
      "layout-rule-agent-live-history-probe",
      "layout-rule-agent-live",
    ],
  ],
  [
    "agent-artifact",
    [
      "layout-rule-agent-picture",
      "layout-rule-agent-picture-version",
      "layout-rule-agent-picture-references",
    ],
  ],
];

/** The pages that read the shell and a few short lists of their own. */
const SHELL_PAGES: readonly (readonly [string, readonly string[]])[] = [
  ["not-found", []],
  ["machines", []],
  ["machine", []],
  ["credentials-machine", ["layout-rule-capabilities", "layout-rule-machine-logins"]],
  // The table question's chips read the questions that cite the spec and the table ask. Done
  // opens its answered ask, whose thread comes in the read of several records, and reads its
  // issue, that issue's empty spec, the reader's Agree marks and the replies she dismissed.
  [
    "done",
    [
      "layout-rule-answered",
      "layout-stress-issue-spec-questions",
      "layout-stress-issue-table-questions",
      "layout-rule-done-ask",
      "layout-rule-done-reads",
      "layout-rule-thread-issue-core-6221",
      "layout-rule-done-spec-text",
      "layout-rule-done-agreements",
      "layout-rule-done-dismissed-replies",
    ],
  ],
  // The page names comments whose words cite `INFRA-5206`, whose chip reads a summary Dispatch
  // refuses.
  ["person", ["layout-rule-person-nodes", "layout-stress-unknown-summary"]],
  [
    "settings",
    [
      "layout-rule-capabilities",
      "layout-rule-credential-grants",
      "layout-rule-agent-tokens",
      "layout-rule-signins",
      "layout-rule-api-whoami",
      "layout-rule-daemon-acme",
      "layout-rule-daemon-core",
      "layout-rule-daemon-ops",
      "layout-rule-daemon-stress",
      "layout-rule-default-assignees",
      "layout-rule-settings-architecture-sources",
      "layout-rule-settings-delivery",
    ],
  ],
  // The Inbox opens its first row, the spec decision, whose reading draws the live spec, and the
  // open approval, whose reading the approval family's entries answer. A session title names
  // `INFRA-5206`, whose chip reads a summary Dispatch refuses.
  [
    "inbox",
    [
      "layout-stress-issue-reads",
      "layout-stress-replies-inbox",
      "layout-stress-unknown-summary",
      "layout-stress-issue",
      "layout-stress-issue-ask",
      "layout-stress-issue-asks",
      "layout-stress-issue-subscribers",
      "layout-stress-issue-spec-text-with-blocks",
      "layout-stress-issue-spec",
      "layout-stress-issue-spec-text",
      "layout-stress-issue-spec-blocks",
      "layout-rule-spec-doc",
      "layout-stress-approval-spec",
      "layout-stress-approval-verification",
      "layout-stress-approval-spec-version",
    ],
  ],
  // The four issues the priorities' descriptions name, whose chips read their summaries.
  [
    "priorities",
    [
      "layout-stress-priorities",
      "layout-rule-summary-core-21",
      "layout-rule-summary-core-24",
      "layout-rule-summary-ops-10",
      "layout-rule-summary-ops-8",
    ],
  ],
  [
    "priorities-backlog",
    ["layout-stress-me-state", "layout-stress-priorities", "layout-rule-backlog-issues"],
  ],
  [
    "priorities-in-flight",
    [
      "layout-stress-me-state",
      "layout-stress-priorities",
      "layout-rule-in-flight-issues-page",
      "layout-rule-in-flight-issues",
    ],
  ],
  [
    "priority",
    [
      "layout-stress-me-state",
      "layout-stress-priorities",
      "layout-rule-priority-issues-page",
      "layout-rule-priority-issues",
      "layout-rule-parent-issue",
      "layout-rule-priority-history",
    ],
  ],
  [
    "project-board",
    [
      "layout-stress-me-state",
      "layout-stress-architecture-sources",
      "layout-stress-project-asks-waiting-count",
      "layout-rule-project-issues",
    ],
  ],
  [
    "project-issues",
    [
      "layout-stress-me-state",
      "layout-stress-architecture-sources",
      "layout-stress-project-asks-waiting-count",
      "layout-rule-project-open-issues",
    ],
  ],
  [
    "project",
    [
      "layout-stress-architecture-sources",
      "layout-stress-project-asks-waiting-count",
      "layout-rule-architecture",
    ],
  ],
  [
    "project-architecture",
    [
      "layout-stress-architecture-sources",
      "layout-stress-project-asks-waiting-count",
      "layout-rule-architecture",
    ],
  ],
  [
    "project-documents",
    [
      "layout-stress-architecture-sources",
      "layout-stress-project-asks-waiting-count",
      "layout-rule-unlinked-documents",
    ],
  ],
  // The runbook's page draws its live document beside its ask and its references.
  [
    "project-document",
    [
      "layout-rule-runbook-by-slug",
      "layout-rule-runbook",
      "layout-rule-runbook-blocks",
      "layout-rule-runbook-text",
      "layout-rule-runbook-comments",
      "layout-rule-runbook-subscribers",
      "layout-rule-runbook-asks",
      "layout-rule-runbook-ask",
      "layout-rule-runbook-ask-reads",
      "layout-rule-runbook-references",
      "layout-rule-runbook-doc",
    ],
  ],
  // The new issue page draws the issue's documents as an outline, with its architecture and the
  // chips its texts name.
  [
    "issue-spec-outline",
    [
      "layout-stress-me-state",
      "layout-stress-priorities",
      "layout-stress-architecture-sources",
      "layout-stress-issue",
      "layout-stress-issue-asks",
      "layout-stress-issue-open-asks",
      "layout-stress-issue-decision-comments",
      "layout-stress-issue-comments",
      "layout-stress-issue-messages",
      "layout-stress-issue-subscribers",
      "layout-stress-issue-unread-replies",
      "layout-stress-issue-coverage",
      "layout-stress-issue-decisions",
      "layout-stress-issue-results",
      "layout-stress-issue-spec-blocks",
      "layout-stress-issue-plan-blocks",
      "layout-stress-issue-verification-blocks",
      "layout-rule-architecture",
      "layout-rule-outline-targets",
    ],
  ],
  // The Peek drawer lists the Inbox: each row reads the subscribers of what it names, and the two
  // reply threads read their issue, its comments and its replies, and the Planner's exchanges.
  [
    "agents",
    [
      "layout-stress-replies-inbox",
      "layout-stress-unknown-summary",
      "layout-stress-issue-subscribers",
      "layout-stress-issue-spec-text-with-blocks",
      "layout-rule-runbook-subscribers",
      "layout-rule-subscribers-core-5",
      "layout-rule-subscribers-core-6222",
      "layout-rule-subscribers-core-6223",
      "layout-rule-subscribers-core-6224",
      "layout-rule-subscribers-core-6225",
      "layout-rule-subscribers-core-6226",
      "layout-rule-subscribers-core-6227",
      "layout-rule-subscribers-core-6229",
      "layout-rule-subscribers-ops-1",
      "layout-rule-thread-issue-core-3",
      "layout-rule-thread-issue-core-6221",
      "layout-rule-thread-comments-core-3",
      "layout-rule-thread-comments-core-6221",
      "layout-rule-thread-replies-core-3",
      "layout-rule-thread-replies-core-6221",
      "layout-rule-planner-messages",
    ],
  ],
  // The Delivery and Pipeline pages draw from their live snapshots alone.
  ["delivery", ["layout-rule-delivery-timeline"]],
  ["pipeline", ["layout-rule-pipeline"]],
];

// Every issue tab reads what the header family's two rows read, the read of several records
// (`layout-stress-issue-reads`) among them.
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
  const layoutRoute = layoutRoutes.find((candidate) => candidate.name === route);
  if (layoutRoute === undefined) throw new Error(`e2e/layout-routes.ts holds no route ${route}`);
  return {
    file: "layout-rule.stub.e2e.ts",
    title: layoutRuleTitle(layoutRoute),
    state,
    entries,
  };
}

function issueRow(route: string, extra: readonly string[] = []): RowSpec {
  return row(route, [...ISSUE_READS, ...extra]);
}

export const layoutRuleRows: readonly RowSpec[] = [
  ...AGENT_VIEWS.map(([route, extra]) => row(route, [...SHELL, ...extra])),
  ...SHELL_PAGES.map(([route, extra]) => row(route, [...SHELL, ...extra])),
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
