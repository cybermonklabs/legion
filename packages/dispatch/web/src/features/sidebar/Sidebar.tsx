import { Status } from "@legion/design/forms";
import { Button, Tooltip } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useEffect, useState, useSyncExternalStore } from "react";
import { useLocation } from "react-router-dom";

import { api } from "../../api/client";
import { prioritySummaryQuery, projectsQuery, userAgentStateQuery } from "../../api/queries";
import type { AuthenticatedUser } from "../../api/types";
import { AGENT_WORKSPACE_PATH } from "../../app-route-paths";
import { PinButton } from "../../components/PinButton";
import { useLiveViews } from "../agent-view/live-views";
import { useAgentPinWrite, usePinnedAgents } from "../agents/pins";
import { totalUnreadReplies, unreadRepliesLabel } from "../agents/unread";
import { useDrawnInboxCount } from "../inbox/useInboxCount";
import { useIssuePageChoice } from "../issue-page/choice";
import { PRIORITIES_PATH } from "../priorities/priority-routes";
import { AgentName, useAgentText } from "../refs/AgentName";
import {
  buildAgentLivePath,
  buildIssuePath,
  buildProjectPath,
  parseIssuePath,
  parseProjectPath,
  routeIsInbox,
  unknownToShell,
} from "../refs/page-routes";
import { AgentWorkspaceNavigation } from "../refs/WorkspaceLink";
import { appKeymap } from "../shell/keymap";
import { NavCount } from "./NavCount";
import { NAV_COLUMNS, NAV_FOCUS, NAV_STACK, NAV_TARGET, NavRow, NavSurface } from "./NavRow";
import { NavSection } from "./NavSection";

type Navigate = (() => void) | undefined;

function PinnedAgentRow({ onNavigate, onUnpin, replace, selected, sessionId, unread }: {
  onNavigate: Navigate;
  onUnpin: () => void;
  replace: boolean;
  selected: boolean;
  sessionId: string;
  unread: number;
}): ReactNode {
  const name = useAgentText(sessionId).sessionText(sessionId, undefined);
  return (
    <li className={NAV_COLUMNS}>
      <NavRow
        aria-current={selected ? "page" : undefined}
        aria-label={name}
        label={name}
        onClick={onNavigate}
        replace={replace}
        to={buildAgentLivePath({ left: sessionId, right: null })}
        workspace
      >
        <AgentName className="flex-1" kind="static" sessionId={sessionId} storedTitle={undefined} />
        <NavCount title={unreadRepliesLabel(unread)} value={unread} />
      </NavRow>
      <PinButton
        className={`${NAV_TARGET} ${NAV_FOCUS} min-w-9! rounded-md! md:min-w-7! any-pointer-coarse:min-w-11!`}
        label={`Unpin ${name} from the sidebar`}
        onClick={onUnpin}
        pinned
        quiet
      />
    </li>
  );
}

function NavInbox({ onNavigate, selected, shortcut }: {
  onNavigate: Navigate;
  selected: boolean;
  shortcut: string | undefined;
}) {
  const { count, pending } = useDrawnInboxCount();
  return (
    <NavRow
      aria-current={selected ? "page" : undefined}
      data-inbox-count-pending={pending || undefined}
      label="Inbox"
      onClick={onNavigate}
      shortcut={shortcut}
      to="/"
    >
      <span className="flex-1">Inbox</span>
      <NavCount attention value={count} />
    </NavRow>
  );
}

const pages = [
  { to: PRIORITIES_PATH, label: "Priorities", detail: "Priorities and the work under them" },
  { to: "/delivery", label: "Delivery", detail: "Deploys, merges, and pipeline failures" },
  { to: "/pipeline", label: "Pipeline", detail: "CI and deploy step timings" },
] as const;

export function Sidebar({ onHide, onNavigate, onOpenInboxDrawer, user }: {
  onHide?: () => void;
  onNavigate?: () => void;
  onOpenInboxDrawer?: () => void;
  user: AuthenticatedUser;
}): ReactNode {
  const { pathname } = useLocation();
  const pinned = useQuery({ queryKey: ["issues", "pinned"], queryFn: () => api.listIssues({ pinned: true }) });
  const projects = useQuery(projectsQuery());
  const prioritySummary = useQuery(prioritySummaryQuery()).data;
  const priorityFaults = prioritySummary === undefined || (prioritySummary.empty ?? "") !== ""
    ? undefined
    : prioritySummary.work_under_no_priority.count + prioritySummary.priority_work_parked.count;
  const agents = useQuery(userAgentStateQuery());
  const agentState = agents.data;
  const unreadReplies = totalUnreadReplies(agentState);
  const pinnedAgents = usePinnedAgents();
  const writePin = useAgentPinWrite();
  const workspace = useContext(AgentWorkspaceNavigation);
  const views = useLiveViews();
  const hasOpenAgents = useSyncExternalStore(views.subscribe, () => views.opened(user.login).length > 0);
  const currentLiveView = workspace?.activeSession;
  const newPage = useIssuePageChoice()[0] === "outline";
  const currentIssue = unknownToShell(pathname, newPage) ? undefined : parseIssuePath(pathname)?.key;
  const currentProject = parseProjectPath(pathname)?.project;
  const onInbox = routeIsInbox(pathname);
  const [shortcuts, setShortcuts] = useState<ReadonlyMap<string, string>>();
  useEffect(() => {
    // AppShell registers its global bindings in the layout phase before this runs.
    setShortcuts(new Map(appKeymap.describe().map(({ id, keys }) => [id, keys[0] ?? ""])));
  }, []);

  return (
    <>
      {onHide === undefined ? null : (
        <div className="absolute top-2 right-2">
          <Tooltip label="Hide sidebar" shortcut={shortcuts?.get("toggle-sidebar")}>
            <Button aria-label="Hide sidebar" onClick={onHide} variant="ghost">‹</Button>
          </Tooltip>
        </div>
      )}
      <NavSurface aria-label="Navigation">
        <div className={NAV_COLUMNS}>
          <NavInbox onNavigate={onNavigate} selected={onInbox} shortcut={shortcuts?.get("go-inbox")} />
          {onOpenInboxDrawer === undefined || onInbox ? null : (
            <Tooltip label="Peek at the inbox without leaving this page" shortcut={shortcuts?.get("inbox-drawer")}>
              <Button aria-label="Peek at the inbox without leaving this page" onClick={onOpenInboxDrawer} variant="ghost">Peek</Button>
            </Tooltip>
          )}
        </div>
        <NavRow
          aria-current={pathname === "/agents" ? "page" : undefined}
          label="Agents"
          onClick={onNavigate}
          shortcut={shortcuts?.get("go-agents")}
          to="/agents"
        >
          <span className="flex-1">Agents</span>
          {unreadReplies === 0 ? null : (
            <span className="text-xs font-semibold text-text-muted">{unreadRepliesLabel(unreadReplies)}</span>
          )}
        </NavRow>
        <NavSection label="Pinned agents" login={user.login} section="agents" loading={agents.isPending} failure={agents.isError}
          retry={() => { void agents.refetch(); }}>
          {pinnedAgents.length === 0 ? (
            <p className="px-2 text-sm text-text-muted" id="rail-pinned-agents">Pin an agent on the Agents page, or in its live view, to keep it here.</p>
          ) : (
            <ul className={NAV_STACK} id="rail-pinned-agents">
              {pinnedAgents.map((sessionId) => (
                <PinnedAgentRow
                  key={sessionId}
                  onNavigate={onNavigate}
                  onUnpin={() => { void writePin(sessionId, false); }}
                  replace={currentLiveView != null}
                  selected={sessionId === currentLiveView}
                  sessionId={sessionId}
                  unread={agentState?.[sessionId]?.unread_replies ?? 0}
                />
              ))}
            </ul>
          )}
        </NavSection>
        {workspace?.shown === true || !hasOpenAgents ? null : (
          <NavRow label="Return to open agent conversations" onClick={onNavigate} to={AGENT_WORKSPACE_PATH}>Agent workspace</NavRow>
        )}
        <ul className={NAV_STACK}>
          {pages.map(({ to, label, detail }) => (
            <li key={to}>
              <NavRow aria-current={pathname === to || (to === PRIORITIES_PATH && pathname.startsWith(`${to}/`)) ? "page" : undefined}
                label={detail} onClick={onNavigate} to={to}>
                <span className="flex-1">{label}<span className="sr-only">{detail}</span></span>
                {to === PRIORITIES_PATH ? <NavCount value={priorityFaults} /> : null}
              </NavRow>
            </li>
          ))}
        </ul>
        {pinned.data?.length === 0 && !pinned.isError ? null : (
          <NavSection label="Pinned" login={user.login} section="pinned" loading={pinned.isPending} failure={pinned.isError}
            retry={() => { void pinned.refetch(); }}>
            <ul className={NAV_STACK}>
              {pinned.data?.map((issue) => (
                <li key={issue.key}>
                  <NavRow aria-current={issue.key === currentIssue ? "page" : undefined} label={`${issue.key}: ${issue.title}`} onClick={onNavigate}
                    to={buildIssuePath({ key: issue.key, kind: "issue" })}>
                    <Status value={{ domain: "issue", state: issue.status }} />
                    <span className="shrink-0 font-medium">{issue.key}</span>
                    <span className="min-w-0 flex-1 truncate text-text-muted">{issue.title}</span>
                    <NavCount value={issue.open_asks} />
                  </NavRow>
                </li>
              ))}
            </ul>
          </NavSection>
        )}
        <NavSection label="Projects" login={user.login} section="projects" loading={projects.isPending} failure={projects.isError}
          retry={() => { void projects.refetch(); }}>
          <ul className={NAV_STACK}>
            {projects.data?.map((project) => (
              <li key={project.key}>
                <NavRow aria-current={project.key === currentProject ? "page" : undefined} label={`${project.name} (${project.key})`}
                  onClick={onNavigate} shortcut={shortcuts?.get("go-project")}
                  to={buildProjectPath({ kind: "project", project: project.key })}>
                  <span className="sr-only">{project.key}</span>
                  <span className="min-w-0 flex-1 wrap-anywhere">{project.name}</span>
                  <NavCount value={project.open_asks} />
                </NavRow>
              </li>
            ))}
          </ul>
        </NavSection>
        {user.kind === "user" ? (
          <NavRow aria-current={pathname === "/settings" ? "page" : undefined} label="Settings" onClick={onNavigate}
            shortcut={shortcuts?.get("go-settings")} to="/settings">Settings</NavRow>
        ) : null}
      </NavSurface>
    </>
  );
}
