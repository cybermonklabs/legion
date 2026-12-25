import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useState, useSyncExternalStore } from "react";
import { Link, useLocation } from "react-router-dom";

import { api } from "../../api/client";
import { prioritySummaryQuery, projectsQuery, userAgentStateQuery } from "../../api/queries";
import type { AuthenticatedUser } from "../../api/types";
import { AGENT_WORKSPACE_PATH, ISSUES_PATH } from "../../app-route-paths";
import { ChevronIcon } from "../../components/DisclosureToggle";
import { PinButton } from "../../components/PinButton";
import {
  railAccentText,
  railActiveBg,
  railBadgeBg,
  railBadgeText,
  railBorder,
  railDangerText,
  railHoverBg,
  railHoverText,
  railMutedText,
  railNeedsYouBadgeBg,
  railNeedsYouBadgeText,
  railSecondaryText,
} from "../../theme/shell-classes";
import { useLiveViews } from "../agent-view/live-views";
import { useAgentPinWrite, usePinnedAgents } from "../agents/pins";
import { totalUnreadReplies, unreadRepliesLabel } from "../agents/unread";
import { InboxCountBadge } from "../inbox/InboxCountBadge";
import { preloadInboxDrawer } from "../inbox/inbox-drawer-loader";
import { useDrawnInboxCount } from "../inbox/useInboxCount";
import { useIssuePageChoice } from "../issue-page/choice";
import { useIssuesAcrossPreview } from "../issues-across/IssuesAcrossPreference";
import { PRIORITIES_PATH } from "../priorities/priority-routes";
import { AgentName, useAgentText } from "../refs/AgentName";
import {
  buildIssuePath,
  buildProjectPath,
  parseIssuePath,
  parseProjectPath,
  routeIsInbox,
  unknownToShell,
} from "../refs/page-routes";
import { AgentWorkspaceNavigation } from "../refs/WorkspaceLink";

const PINNED_AGENTS_ID = "rail-pinned-agents";

function PinnedAgentRow({
  onNavigate,
  onUnpin,
  replace,
  selected,
  sessionId,
  unread,
}: {
  onNavigate: (() => void) | undefined;
  onUnpin: () => void;
  replace: boolean;
  selected: boolean;
  sessionId: string;
  unread: number;
}): ReactNode {
  const name = useAgentText(sessionId).sessionText(sessionId, undefined);
  return (
    <li
      aria-current={selected ? "page" : undefined}
      // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
      className={`flex items-center gap-2 rounded px-2 text-sm ${selected ? railActiveBg : ""}`}
    >
      <AgentName
        className="min-w-0 flex-1"
        onNavigate={onNavigate}
        replace={replace}
        sessionId={sessionId}
        storedTitle={undefined}
      />
      {unread === 0 ? null : (
        <span
          // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
          className={`shrink-0 rounded-full px-1.5 py-0.5 text-xs ${railBadgeBg} ${railBadgeText}`}
          title={unreadRepliesLabel(unread)}
        >
          {unread}
        </span>
      )}
      <PinButton label={`Unpin ${name} from the sidebar`} onClick={onUnpin} pinned quiet />
    </li>
  );
}

function RailRow({
  badge,
  detail,
  detailUnder = false,
  label,
  onNavigate,
  selected,
  to,
}: {
  badge: number | undefined;
  detail: string;
  detailUnder?: boolean;
  label: string;
  onNavigate: (() => void) | undefined;
  selected: boolean;
  to: string;
}): ReactNode {
  return (
    <li>
      <Link
        aria-current={selected ? "page" : undefined}
        className={
          selected
            ? // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
              `flex items-baseline gap-2 rounded px-2 py-1.5 text-sm font-medium ${railActiveBg} ${railAccentText}`
            : // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
              `flex items-baseline gap-2 rounded px-2 py-1.5 text-sm ${railHoverBg}`
        }
        onClick={onNavigate}
        to={to}
      >
        <span
          className={
            detailUnder
              ? "flex min-w-0 flex-1 flex-col"
              : "flex min-w-0 flex-1 items-baseline gap-2"
          }
        >
          {detailUnder ? (
            <>
              <span className="font-medium">{label}</span>
              <span className={`text-xs font-normal ${railSecondaryText}`}>{detail}</span>
            </>
          ) : (
            <>
              <span className="shrink-0 font-medium whitespace-nowrap">{label}</span>
              <span className={`min-w-0 flex-1 [overflow-wrap:anywhere] ${railSecondaryText}`}>
                {detail}
              </span>
            </>
          )}
        </span>
        {badge === undefined ? null : (
          <span
            // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
            className={`shrink-0 rounded-full px-1.5 py-0.5 text-xs ${railBadgeBg} ${railBadgeText}`}
          >
            {badge}
          </span>
        )}
      </Link>
    </li>
  );
}

function RailInboxLink({ onNavigate }: { onNavigate: (() => void) | undefined }): ReactNode {
  const { count, pending } = useDrawnInboxCount();
  return (
    <Link
      // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
      className={`mt-1 flex flex-1 items-baseline gap-2 rounded px-2 py-1.5 text-sm font-medium ${railSecondaryText} ${railHoverBg} ${railHoverText}`}
      data-inbox-count-pending={pending || undefined}
      onClick={onNavigate}
      to="/"
    >
      <span>Inbox</span>
      {}
      <InboxCountBadge count={count ?? 0} />
    </Link>
  );
}

export function Sidebar({
  onHide,
  onNavigate,
  onOpenInboxDrawer,
  user,
}: {
  onHide?: () => void;
  onNavigate?: () => void;
  onOpenInboxDrawer?: () => void;
  user: AuthenticatedUser;
}): ReactNode {
  const location = useLocation();
  const pinned = useQuery({
    queryKey: ["issues", "pinned"],
    queryFn: () => api.listIssues({ pinned: true }),
  });
  const projects = useQuery(projectsQuery());
  const prioritySummary = useQuery(prioritySummaryQuery()).data;
  const priorityFaults =
    prioritySummary === undefined || (prioritySummary.empty ?? "") !== ""
      ? undefined
      : prioritySummary.work_under_no_priority.count + prioritySummary.priority_work_parked.count;
  const agentState = useQuery(userAgentStateQuery()).data;
  const unreadReplies = totalUnreadReplies(agentState);
  const pinnedAgents = usePinnedAgents();
  const writePin = useAgentPinWrite();
  const [agentsOpen, setAgentsOpen] = useState(true);
  const workspace = useContext(AgentWorkspaceNavigation);
  const views = useLiveViews();
  const hasOpenAgents = useSyncExternalStore(
    views.subscribe,
    () => views.opened(user.login).length > 0
  );
  const currentLiveView = workspace?.activeSession;
  const newPage = useIssuePageChoice()[0] === "outline";
  const [issuesAcross] = useIssuesAcrossPreview();
  const currentIssue = unknownToShell(location.pathname, newPage)
    ? undefined
    : parseIssuePath(location.pathname)?.key;
  const currentProject = parseProjectPath(location.pathname)?.project;

  const hideControl =
    onHide === undefined ? null : (
      // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
      <button
        aria-label="Hide sidebar"
        className={`absolute top-2 right-2 min-h-11 min-w-11 rounded-lg text-sm font-medium ${railHoverBg}`}
        onClick={onHide}
        type="button"
      >
        <span aria-hidden="true">‹</span>
      </button>
    );

  if (pinned.isPending || projects.isPending) {
    return (
      <>
        {hideControl}
        {}
        <p className={`mt-8 text-sm ${railMutedText}`} data-inbox-count-pending="">
          Loading navigation…
        </p>
      </>
    );
  }
  if (pinned.isError || projects.isError) {
    return (
      <>
        {hideControl}
        <p className={`mt-8 text-sm ${railDangerText}`}>Could not load navigation.</p>
      </>
    );
  }

  return (
    <>
      {hideControl}
      {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
      <nav aria-label="Navigation" className="mt-8 space-y-5">
        <section className="flex items-center gap-1">
          <RailInboxLink onNavigate={onNavigate} />
          {}
          {onOpenInboxDrawer === undefined || routeIsInbox(location.pathname) ? null : (
            // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
            <button
              aria-label="Peek at the inbox without leaving this page"
              // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
              className={`mt-1 shrink-0 rounded px-2 py-1.5 text-sm font-medium ${railSecondaryText} ${railHoverBg} ${railHoverText}`}
              onClick={onOpenInboxDrawer}
              onFocus={preloadInboxDrawer}
              onPointerEnter={preloadInboxDrawer}
              type="button"
            >
              Peek
            </button>
          )}
        </section>
        <section>
          <div className="flex items-center gap-1">
            <Link
              aria-current={location.pathname === "/agents" ? "page" : undefined}
              className={
                location.pathname === "/agents"
                  ? // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
                    `mt-1 flex min-w-0 flex-1 items-baseline gap-2 rounded px-2 py-1.5 text-sm font-medium ${railActiveBg} ${railAccentText}`
                  : // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
                    `mt-1 flex min-w-0 flex-1 items-baseline gap-2 rounded px-2 py-1.5 text-sm font-medium ${railSecondaryText} ${railHoverBg} ${railHoverText}`
              }
              onClick={onNavigate}
              to="/agents"
            >
              <span>Agents</span>
              {unreadReplies === 0 ? null : (
                <span
                  // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
                  className={`rounded-full px-1.5 py-0.5 text-xs ${railNeedsYouBadgeBg} ${railNeedsYouBadgeText}`}
                >
                  {unreadRepliesLabel(unreadReplies)}
                </span>
              )}
            </Link>
            {}
            {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
            <button
              aria-controls={PINNED_AGENTS_ID}
              aria-expanded={agentsOpen}
              aria-label={agentsOpen ? "Hide pinned agents" : "Show pinned agents"}
              // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
              className={`mt-1 flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded ${railSecondaryText} ${railHoverBg} ${railHoverText}`}
              onClick={() => setAgentsOpen(!agentsOpen)}
              type="button"
            >
              <ChevronIcon expanded={agentsOpen} />
            </button>
          </div>
          {agentsOpen ? (
            pinnedAgents.length === 0 ? (
              <p className={`mt-1 px-2 text-sm ${railMutedText}`} id={PINNED_AGENTS_ID}>
                Pin an agent on the Agents page, or in its live view, to keep it here.
              </p>
            ) : (
              // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
              <ul className="mt-1 space-y-0.5" id={PINNED_AGENTS_ID}>
                {pinnedAgents.map((sessionId) => (
                  <PinnedAgentRow
                    key={sessionId}
                    onNavigate={onNavigate}
                    onUnpin={() => writePin(sessionId, false)}
                    replace={currentLiveView != null}
                    selected={sessionId === currentLiveView}
                    sessionId={sessionId}
                    unread={agentState?.[sessionId]?.unread_replies ?? 0}
                  />
                ))}
              </ul>
            )
          ) : null}
          {workspace?.shown === true || !hasOpenAgents ? null : (
            <Link
              // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
              className={`mt-1 block rounded px-2 py-1.5 text-sm font-medium ${railSecondaryText} ${railHoverBg} ${railHoverText}`}
              onClick={onNavigate}
              to={AGENT_WORKSPACE_PATH}
            >
              Agent workspace
            </Link>
          )}
        </section>
        <section>
          {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
          <ul className="mt-1 space-y-0.5">
            {issuesAcross ? (
              <RailRow
                badge={undefined}
                detail="Open issues across projects"
                detailUnder
                label="Issues"
                onNavigate={onNavigate}
                selected={location.pathname === ISSUES_PATH}
                to={ISSUES_PATH}
              />
            ) : null}
            <RailRow
              badge={priorityFaults}
              detail="Priorities and the work under them"
              detailUnder
              label="Priorities"
              onNavigate={onNavigate}
              selected={
                location.pathname === PRIORITIES_PATH ||
                location.pathname.startsWith(`${PRIORITIES_PATH}/`)
              }
              to={PRIORITIES_PATH}
            />
            <RailRow
              badge={undefined}
              detail="Deploys, merges, and pipeline failures"
              detailUnder
              label="Delivery"
              onNavigate={onNavigate}
              selected={location.pathname === "/delivery"}
              to="/delivery"
            />
          </ul>
        </section>
        {pinned.data.length === 0 ? null : (
          <section>
            <h2 className={`px-2 text-xs font-semibold ${railMutedText}`}>Pinned</h2>
            {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
            <ul className="mt-1 space-y-0.5">
              {pinned.data.map((issue) => (
                <RailRow
                  badge={issue.open_asks === 0 ? undefined : issue.open_asks}
                  detail={issue.title}
                  key={issue.key}
                  label={issue.key}
                  onNavigate={onNavigate}
                  selected={issue.key === currentIssue}
                  to={buildIssuePath({ key: issue.key, kind: "issue" })}
                />
              ))}
            </ul>
          </section>
        )}
        <section>
          <h2 className={`px-2 text-xs font-semibold ${railMutedText}`}>Projects</h2>
          {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
          <ul className="mt-1 space-y-0.5">
            {projects.data.map((project) => (
              <RailRow
                badge={
                  project.open_asks === undefined || project.open_asks === 0
                    ? undefined
                    : project.open_asks
                }
                detail={project.name}
                key={project.key}
                label={project.key}
                onNavigate={onNavigate}
                selected={project.key === currentProject}
                to={buildProjectPath({ kind: "project", project: project.key })}
              />
            ))}
          </ul>
        </section>
        {user.kind === "user" ? (
          <div className={`border-t pt-4 ${railBorder}`}>
            <Link
              // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
              className={`block rounded px-2 py-1.5 text-sm font-medium ${railSecondaryText} ${railHoverBg} ${railHoverText}`}
              onClick={onNavigate}
              to="/settings"
            >
              Settings
            </Link>
          </div>
        ) : null}
      </nav>
    </>
  );
}
