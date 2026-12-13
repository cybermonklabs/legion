import { join } from "node:path";
import { fileURLToPath } from "node:url";
import type { TooltipCallerEntry } from "@legion/design/checks/design-app";

const source = fileURLToPath(new URL("../src/", import.meta.url));

const shellRoutes = [
  "inbox", "answers", "agents", "broadcasts", "broadcast", "agent-live", "agent-artifact",
  "machines", "machine", "issue", "priorities", "priority", "project", "project-document",
  "machine-login", "settings", "delivery", "pipeline", "person", "not-found",
] as const;

function caller(
  component: string,
  file: string,
  cases: TooltipCallerEntry["cases"]
): TooltipCallerEntry {
  return { component, file: join(source, file), cases };
}

export const ISSUE_TOOLTIP_CALLERS: readonly TooltipCallerEntry[] = [
  caller("PinButton", "components/PinButton.tsx", [
    { id: "issue-header-pin", route: "issue", context: "page" },
    { id: "issue-activity-pin", route: "issue", context: "page" },
    { id: "issue-outline-history-upload-pin", route: "issue", context: "suppressed" },
    { id: "issue-outline-history-upload-phone-pin", route: "issue", context: "suppressed" },
    { id: "agent-live-pin", route: "agent-live", context: "page" },
    ...shellRoutes.map((route) => ({
      id: `${route}-shell-sidebar-unpin`, route, context: "shell" as const,
    })),
  ]),
  caller("ActivityTab", "features/activity/ActivityTab.tsx", [
    { id: "issue-activity-person-author", route: "issue", context: "page" },
    { id: "issue-activity-session-author", route: "issue", context: "page" },
    { id: "issue-activity-untitled-author", route: "issue", context: "page" },
  ]),
  caller("EarlierApproval", "features/ask-body/EarlierApproval.tsx", [
    { id: "issue-conversation-earlier-approval", route: "issue", context: "page" },
    { id: "agents-shell-earlier-approval", route: "agents", context: "shell" },
    { id: "inbox-earlier-approval", route: "inbox", context: "page" },
    { id: "project-document-earlier-approval", route: "project-document", context: "page" },
    { id: "issue-outline-earlier-approval", route: "issue", context: "suppressed" },
  ]),
  caller("ReplyButton", "features/conversation/ReplyButton.tsx", [
    { id: "issue-conversation-reply", route: "issue", context: "page" },
    { id: "agents-targeted-message-reply", route: "agents", context: "page" },
  ]),
  caller("ArtifactHeader", "features/artifacts/ArtifactHeader.tsx", [
    { id: "issue-document-stale-approval", route: "issue", context: "page" },
    { id: "issue-document-version-stale-approval", route: "issue", context: "page" },
    { id: "issue-document-diff-stale-approval", route: "issue", context: "page" },
    { id: "project-document-stale-approval", route: "project-document", context: "page" },
    { id: "project-document-version-stale-approval", route: "project-document", context: "page" },
    { id: "project-document-diff-stale-approval", route: "project-document", context: "page" },
  ]),
  caller("ArtifactRow", "features/artifacts/ArtifactsTab.tsx", [
    { id: "issue-artifacts-stale-approval", route: "issue", context: "page" },
    { id: "issue-artifacts-primary-stale-approval", route: "issue", context: "page" },
  ]),
  caller("DocumentRow", "features/project/DocumentList.tsx", [
    { id: "project-documents-stale-approval", route: "project", context: "page" },
    { id: "project-documents-issue-stale-approval", route: "project", context: "page" },
  ]),
  caller("ApprovalChip", "features/doc/ApprovalChip.tsx", [
    { id: "issue-header-stale-approval", route: "issue", context: "page" },
    { id: "inbox-stale-approval", route: "inbox", context: "page" },
    { id: "inbox-phone-stale-approval", route: "inbox", context: "page" },
    { id: "issue-plan-stale-approval", route: "issue", context: "page" },
    { id: "issue-dashboard-stale-approval", route: "issue", context: "suppressed" },
    { id: "issue-outline-dashboard-stale-approval", route: "issue", context: "suppressed" },
    { id: "issue-outline-stale-approval", route: "issue", context: "suppressed" },
  ]),
  caller("ConnectionDot", "features/doc/ConnectionDot.tsx", [
    { id: "issue-spec-connection", route: "issue", context: "page" },
    { id: "project-document-connection", route: "project-document", context: "page" },
  ]),
  caller("ProofDocument", "features/doc/ProofDocument.tsx", [
    { id: "issue-spec-open-decision", route: "issue", context: "page" },
    { id: "project-document-open-decision", route: "project-document", context: "page" },
  ]),
  caller("GitHubLink", "features/issue/GitHubLink.tsx", [
    { id: "issue-details-unsafe-link", route: "issue", context: "page" },
    { id: "issue-details-plain-link", route: "issue", context: "page" },
    { id: "issue-details-pull-request", route: "issue", context: "page" },
    { id: "issue-child-unsafe-link", route: "issue", context: "page" },
    { id: "project-architecture-unsafe-link", route: "project", context: "page" },
    { id: "issue-outline-plain-link", route: "issue", context: "suppressed" },
    { id: "issue-outline-unsafe-link", route: "issue", context: "suppressed" },
  ]),
  caller("IssueComponentsLine", "features/issue/IssueComponentsLine.tsx", [
    { id: "issue-details-retired-component", route: "issue", context: "page" },
    { id: "issue-outline-retired-component", route: "issue", context: "suppressed" },
  ]),
  caller("IssueHeader", "features/issue/IssueHeader.tsx", [
    { id: "issue-opened-by-person", route: "issue", context: "page" },
    { id: "issue-opened-by-session", route: "issue", context: "page" },
    { id: "issue-opened-by-untitled", route: "issue", context: "page" },
    { id: "issue-reopen", route: "issue", context: "page" },
    { id: "issue-release-claim", route: "issue", context: "page" },
    { id: "issue-route-refilling", route: "issue", context: "page" },
  ]),
  caller("Entry", "features/issue-page/history-entries.tsx", [
    { id: "issue-outline-history-pin", route: "issue", context: "suppressed" },
    { id: "issue-outline-history-event-phone-pin", route: "issue", context: "suppressed" },
  ]),
  caller("HandoffParts", "features/issue-page/history-entries.tsx", [
    { id: "issue-outline-history-handoff-pin", route: "issue", context: "suppressed" },
    { id: "issue-outline-history-handoff-phone-pin", route: "issue", context: "suppressed" },
    { id: "issue-outline-history-run-handoff-pin", route: "issue", context: "suppressed" },
    { id: "issue-outline-history-run-handoff-phone-pin", route: "issue", context: "suppressed" },
  ]),
  caller("IssueRouteDetails", "features/issue/IssueHeaderForms.tsx", [
    { id: "issue-details-route", route: "issue", context: "page" },
  ]),
  caller("ProgressChips", "features/issue/ProgressChips.tsx", [
    ...["tasks", "children"].flatMap((noun) => [
      { id: `issue-header-progress-${noun}`, route: "issue", context: "page" as const },
      { id: `project-board-progress-${noun}`, route: "project", context: "page" as const },
      { id: `project-list-progress-${noun}`, route: "project", context: "page" as const },
      { id: `priority-work-progress-${noun}`, route: "priority", context: "page" as const },
      { id: `priorities-none-progress-${noun}`, route: "priorities", context: "page" as const },
      { id: `priorities-backlog-progress-${noun}`, route: "priorities", context: "page" as const },
    ]),
  ]),
  caller("RepositoryList", "features/issue/RepoControl.tsx", [
    { id: "issue-details-own-repository", route: "issue", context: "page" },
    { id: "issue-details-inherited-repository", route: "issue", context: "page" },
  ]),
  caller("RouteReachUnknownMarker", "features/issue/RouteReach.tsx", [
    { id: "issue-header-route-unknown", route: "issue", context: "page" },
    { id: "issue-outline-route-unknown", route: "issue", context: "suppressed" },
    { id: "inbox-recipient-route-unknown", route: "inbox", context: "page" },
    { id: "issue-recipient-route-unknown", route: "issue", context: "page" },
    { id: "answers-recipient-route-unknown", route: "answers", context: "page" },
  ]),
  caller("UnresponsiveRouteMarker", "features/issue/RouteReach.tsx", [
    { id: "issue-header-route-unresponsive", route: "issue", context: "page" },
    { id: "issue-outline-route-unresponsive", route: "issue", context: "suppressed" },
  ]),
  caller("UnreachableRoute", "features/issue/RouteReach.tsx", [
    { id: "issue-header-route-unreachable", route: "issue", context: "page" },
    { id: "project-board-route-unreachable", route: "project", context: "page" },
    { id: "project-list-route-unreachable", route: "project", context: "page" },
    { id: "priority-work-route-unreachable", route: "priority", context: "page" },
    { id: "priorities-none-route-unreachable", route: "priorities", context: "page" },
    { id: "priorities-backlog-route-unreachable", route: "priorities", context: "page" },
    { id: "inbox-recipient-route-unreachable", route: "inbox", context: "page" },
    { id: "issue-recipient-route-unreachable", route: "issue", context: "page" },
    { id: "answers-recipient-route-unreachable", route: "answers", context: "page" },
    { id: "issue-outline-route-unreachable", route: "issue", context: "suppressed" },
  ]),
  caller("SubscribedAgents", "features/issue/SubscribedAgents.tsx", [
    { id: "issue-details-subscriber-id", route: "issue", context: "page" },
    { id: "issue-details-unsubscribe-disabled", route: "issue", context: "page" },
    { id: "project-document-subscriber-id", route: "project-document", context: "page" },
    { id: "project-document-unsubscribe-disabled", route: "project-document", context: "page" },
    { id: "issue-outline-subscriber-id", route: "issue", context: "suppressed" },
    { id: "issue-outline-unsubscribe-disabled", route: "issue", context: "suppressed" },
  ]),
  caller("Time", "features/steps/StepsTab.tsx", [
    { id: "issue-steps-started-time", route: "issue", context: "page" },
    { id: "issue-steps-ended-time", route: "issue", context: "page" },
    { id: "issue-outline-history-run-time", route: "issue", context: "suppressed" },
  ]),
  caller("Commits", "features/steps/StepsTab.tsx", [
    { id: "issue-steps-commits", route: "issue", context: "page" },
  ]),
];
