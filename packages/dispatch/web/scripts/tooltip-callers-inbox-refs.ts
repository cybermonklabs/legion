import { join } from "node:path";
import { fileURLToPath } from "node:url";
import type { TooltipCallerEntry } from "@legion/design/checks/design-app";

const source = fileURLToPath(new URL("../src/", import.meta.url));

const timestampShellRoutes = [
  "inbox",
  "answers",
  "agents",
  "broadcasts",
  "broadcast",
  "agent-live",
  "agent-artifact",
  "machines",
  "machine",
  "issue",
  "priorities",
  "priority",
  "project",
  "project-document",
  "machine-login",
  "settings",
  "delivery",
  "pipeline",
  "person",
  "not-found",
] as const;

export const INBOX_REFS_TOOLTIP_CALLERS: readonly TooltipCallerEntry[] = [
  {
    component: "RequestAwaits",
    file: join(source, "features/inbox/ApprovalRequestReview.tsx"),
    cases: [
      { id: "inbox-request-awaits-many", route: "inbox", context: "page" },
      { id: "inbox-request-awaits-one", route: "inbox", context: "page" },
    ],
  },
  {
    component: "AskOwnerLink",
    file: join(source, "features/inbox/AskOwnerLink.tsx"),
    cases: [
      { id: "inbox-owner-issue-strip", route: "inbox", context: "page" },
      { id: "inbox-owner-document-strip", route: "inbox", context: "page" },
    ],
  },
  {
    component: "ThreadOwnerLine",
    file: join(source, "features/inbox/AskOwnerLink.tsx"),
    cases: [
      { id: "inbox-agent-owner-short", route: "inbox", context: "page" },
      { id: "inbox-agent-owner-phone", route: "inbox", context: "page" },
      { id: "inbox-agent-owner-pane", route: "inbox", context: "page" },
      { id: "agents-shell-agent-owner", route: "agents", context: "shell" },
      { id: "issue-shell-agent-owner", route: "issue", context: "shell" },
    ],
  },
  {
    component: "AskRecipients",
    file: join(source, "features/inbox/AskRecipients.tsx"),
    cases: [
      { id: "inbox-recipient-follower", route: "inbox", context: "page" },
      { id: "inbox-recipient-reached", route: "inbox", context: "page" },
      { id: "inbox-recipient-bare-route", route: "inbox", context: "page" },
      { id: "inbox-recipient-subscriber", route: "inbox", context: "page" },
      { id: "inbox-recipient-broad-subscription", route: "inbox", context: "page" },
    ],
  },
  {
    component: "AskThreadDisclosure",
    file: join(source, "features/inbox/AskThreadDisclosure.tsx"),
    cases: [{ id: "issue-thread-disclosure-read-error", route: "issue", context: "page" }],
  },
  {
    component: "RowPriorityTag",
    file: join(source, "features/inbox/RowMarks.tsx"),
    cases: [
      { id: "inbox-inherited-priority-ask", route: "inbox", context: "page" },
      { id: "inbox-inherited-priority-thread", route: "inbox", context: "page" },
    ],
  },
  {
    component: "ThreadTitle",
    file: join(source, "features/inbox/ThreadTitle.tsx"),
    cases: [
      { id: "inbox-deleted-thread-title", route: "inbox", context: "page" },
      { id: "agents-shell-deleted-thread-title", route: "agents", context: "shell" },
      { id: "issue-shell-deleted-thread-title", route: "issue", context: "shell" },
    ],
  },
  {
    component: "AgentUnresponsiveNote",
    file: join(source, "features/refs/AgentName.tsx"),
    cases: [
      { id: "agents-unresponsive-note", route: "agents", context: "page" },
      { id: "agent-live-unresponsive-note", route: "agent-live", context: "page" },
    ],
  },
  {
    component: "MarkdownPreview",
    file: join(source, "features/refs/MarkdownPreview.tsx"),
    cases: [
      { id: "inbox-question-preview", route: "inbox", context: "page" },
      { id: "inbox-thread-preview-link", route: "inbox", context: "page" },
      { id: "broadcasts-preview-link", route: "broadcasts", context: "page" },
      { id: "person-node-preview", route: "person", context: "page" },
      { id: "agents-shell-thread-preview", route: "agents", context: "shell" },
      { id: "issue-shell-thread-preview", route: "issue", context: "shell" },
    ],
  },
  {
    component: "RefRowDetail",
    file: join(source, "features/refs/RefPickerList.tsx"),
    cases: [
      { id: "issue-picker-detail", route: "issue", context: "page" },
      { id: "issue-picker-agent-detail", route: "issue", context: "page" },
      { id: "agent-live-picker-detail", route: "agent-live", context: "page" },
      { id: "agent-live-picker-agent-detail", route: "agent-live", context: "page" },
      { id: "project-document-picker-detail", route: "project-document", context: "page" },
      { id: "issue-outline-picker-detail", route: "issue", context: "suppressed" },
    ],
  },
  {
    component: "RefPickerList",
    file: join(source, "features/refs/RefPickerList.tsx"),
    cases: [
      { id: "issue-picker-session-id", route: "issue", context: "page" },
      { id: "project-document-picker-session-id", route: "project-document", context: "page" },
      { id: "issue-outline-picker-session-id", route: "issue", context: "suppressed" },
      { id: "issue-outline-picker-oversized-option", route: "issue", context: "suppressed" },
    ],
  },
  {
    component: "AgentStateMark",
    file: join(source, "features/refs/SessionName.tsx"),
    cases: [
      { id: "agents-running-state-mark", route: "agents", context: "page" },
      { id: "issue-picker-state-mark", route: "issue", context: "page" },
      { id: "issue-outline-picker-state-mark", route: "issue", context: "suppressed" },
    ],
  },
  {
    component: "SessionSpan",
    file: join(source, "features/refs/SessionName.tsx"),
    cases: [
      { id: "agents-fallback-session-id", route: "agents", context: "page" },
      { id: "agent-live-fallback-session-id", route: "agent-live", context: "page" },
      { id: "issue-picker-fallback-session-id", route: "issue", context: "page" },
      { id: "issue-outline-picker-fallback-session-id", route: "issue", context: "suppressed" },
    ],
  },
  {
    component: "SessionAgentControl",
    file: join(source, "features/refs/SessionName.tsx"),
    cases: [{ id: "agents-open-live-link", route: "agents", context: "page" }],
  },
  {
    component: "Timestamp",
    file: join(source, "features/refs/Timestamp.tsx"),
    cases: [
      { id: "issue-map-timestamp", route: "issue", context: "page" },
      { id: "inbox-thread-timestamp", route: "inbox", context: "page" },
      { id: "agents-activity-timestamp", route: "agents", context: "page" },
      { id: "broadcasts-sent-timestamp", route: "broadcasts", context: "page" },
      { id: "broadcast-sent-timestamp", route: "broadcast", context: "page" },
      { id: "person-node-timestamp", route: "person", context: "page" },
      { id: "project-document-list-timestamp", route: "project", context: "page" },
      { id: "project-issue-created-timestamp", route: "project", context: "page" },
      { id: "project-source-sync-timestamp", route: "project", context: "page" },
      { id: "project-document-version-timestamp", route: "project-document", context: "page" },
      { id: "agent-artifact-upload-timestamp", route: "agent-artifact", context: "page" },
      { id: "priorities-newest-event-timestamp", route: "priorities", context: "page" },
      { id: "priority-history-timestamp", route: "priority", context: "page" },
      { id: "settings-project-timestamp", route: "settings", context: "page" },
      { id: "agent-live-seen-timestamp", route: "agent-live", context: "page" },
      { id: "issue-activity-timestamp", route: "issue", context: "page" },
      { id: "machine-login-requested-timestamp", route: "machine-login", context: "page" },
      { id: "machine-login-expires-timestamp", route: "machine-login", context: "page" },
      { id: "issue-claim-timestamp", route: "issue", context: "page" },
      { id: "project-board-claim-timestamp", route: "project", context: "page" },
      { id: "project-list-claim-timestamp", route: "project", context: "page" },
      { id: "issue-outline-claim-timestamp", route: "issue", context: "suppressed" },
      { id: "issue-picker-timestamp", route: "issue", context: "page" },
      { id: "issue-outline-picker-timestamp", route: "issue", context: "suppressed" },
      { id: "issue-outline-collaborator-legion-timestamp", route: "issue", context: "suppressed" },
      { id: "issue-outline-collaborator-person-timestamp", route: "issue", context: "suppressed" },
      { id: "issue-outline-history-event-timestamp", route: "issue", context: "suppressed" },
      { id: "issue-outline-history-handoff-timestamp", route: "issue", context: "suppressed" },
      { id: "issue-outline-history-turn-timestamp", route: "issue", context: "suppressed" },
      { id: "issue-outline-record-entry-timestamp", route: "issue", context: "suppressed" },
      { id: "issue-outline-record-entry-deleted-timestamp", route: "issue", context: "suppressed" },
      { id: "issue-outline-thread-row-timestamp", route: "issue", context: "suppressed" },
      ...timestampShellRoutes.map((route) => ({
        id: `${route}-shell-timestamp`,
        route,
        context: "shell" as const,
      })),
    ],
  },
  {
    component: "ClaimChip",
    file: join(source, "features/issue/ClaimChip.tsx"),
    cases: [
      { id: "issue-named-claim-facts", route: "issue", context: "page" },
      { id: "issue-untitled-claim-facts", route: "issue", context: "page" },
      { id: "issue-human-claim-facts", route: "issue", context: "page" },
      { id: "project-board-named-claim-facts", route: "project", context: "page" },
      { id: "project-board-untitled-claim-facts", route: "project", context: "page" },
      { id: "project-list-named-claim-facts", route: "project", context: "page" },
      { id: "project-list-untitled-claim-facts", route: "project", context: "page" },
      { id: "issue-outline-claim-facts", route: "issue", context: "suppressed" },
    ],
  },
];
