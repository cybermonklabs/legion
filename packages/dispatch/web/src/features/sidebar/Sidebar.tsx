import { Button, IconButton } from "@legion/design/ui/compact";
import { DeferredTooltip as Tooltip } from "@legion/design/ui/deferred-tooltip";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useRef, useState, useSyncExternalStore } from "react";
import { useLocation } from "react-router-dom";

import { api } from "../../api/client";
import { prioritySummaryQuery, projectsQuery, userAgentStateQuery } from "../../api/queries";
import type { AuthenticatedUser } from "../../api/types";
import { AGENT_WORKSPACE_PATH } from "../../app-route-paths";
import { heldPress } from "../../components/held-press";
import { useLiveViews } from "../agent-view/live-views";
import { useAgentPinWrite, usePinnedAgents } from "../agents/pins";
import { totalUnreadReplies, unreadRepliesLabel } from "../agents/unread";
import { preloadInboxDrawer } from "../inbox/inbox-drawer-loader";
import { useDrawnInboxCount } from "../inbox/useInboxCount";
import { useIssuePageChoice } from "../issue-page/choice";
import { PRIORITIES_PATH } from "../priorities/priority-routes";
import { useAgentText } from "../refs/AgentName";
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
import { NavRow, NavSurface } from "./NavRow";
import { NavSection } from "./NavSection";

const LIST = "flex min-w-0 flex-col gap-2 md:any-pointer-coarse:gap-4";
const LINE = "flex min-w-0 items-center gap-2 md:any-pointer-coarse:gap-4";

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
}) {
  const [lastTitle, setLastTitle] = useState(`Agent ${sessionId.split("-")[0]}`);
  const name = useAgentText(sessionId).sessionText(sessionId, lastTitle);
  if (name !== lastTitle) setLastTitle(name);
  return (
    <li
      aria-current={selected ? "page" : undefined}
      className={`${LINE} any-pointer-coarse:[&>button]:min-w-11`}
    >
      <NavRow
        active={selected}
        agent={sessionId}
        label={name}
        onNavigate={onNavigate}
        replace={replace}
        to={buildAgentLivePath({ left: sessionId, right: null })}
      />
      {unread > 0 ? (
        <span className="text-xs text-text-muted" title={unreadRepliesLabel(unread)}>
          {unread}
        </span>
      ) : null}
      <Tooltip label={`Unpin ${name} from the sidebar`} shortcut="Enter">
        <IconButton
          aria-pressed
          icon="pin"
          label={`Unpin ${name} from the sidebar`}
          {...heldPress(false, onUnpin)}
        />
      </Tooltip>
    </li>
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
  const { pathname } = useLocation();
  const pinned = useQuery({
    queryKey: ["issues", "pinned"],
    queryFn: () => api.listIssues({ pinned: true }),
  });
  const projects = useQuery(projectsQuery());
  const projectRegion = useRef<HTMLElement>(null);
  const summary = useQuery(prioritySummaryQuery());
  const priorities = summary.data;
  const faults =
    priorities && !priorities.empty
      ? priorities.work_under_no_priority.count + priorities.priority_work_parked.count
      : undefined;
  const agents = useQuery(userAgentStateQuery());
  const unread = totalUnreadReplies(agents.data);
  const pinnedAgents = usePinnedAgents();
  const writePin = useAgentPinWrite();
  const workspace = useContext(AgentWorkspaceNavigation);
  const views = useLiveViews();
  const hasOpenAgents = useSyncExternalStore(
    views.subscribe,
    () => views.opened(user.login).length > 0
  );
  const current = workspace?.activeSession;
  const outline = useIssuePageChoice()[0] === "outline";
  const issueKey = unknownToShell(pathname, outline) ? undefined : parseIssuePath(pathname)?.key;
  const projectKey = parseProjectPath(pathname)?.project;
  const { count, pending } = useDrawnInboxCount();
  return (
    <NavSurface>
      {onHide ? (
        <div className="absolute top-5 right-5">
          <Tooltip label="Hide sidebar" shortcut="Shift+S">
            <IconButton icon="chevron-left" label="Hide sidebar" onClick={onHide} />
          </Tooltip>
        </div>
      ) : null}
      {pinned.isPending || projects.isPending ? (
        <p className="sr-only">Loading navigation…</p>
      ) : null}
      <div className={LINE}>
        <NavRow
          active={routeIsInbox(pathname)}
          attention
          count={count}
          label="Inbox"
          onNavigate={onNavigate}
          pending={pending}
          shortcut="g i"
          to="/"
        />
        {onOpenInboxDrawer && !routeIsInbox(pathname) ? (
          <Tooltip label="Peek at the inbox without leaving this page" shortcut="i">
            <Button
              aria-label="Peek at the inbox without leaving this page"
              onClick={onOpenInboxDrawer}
              onFocus={preloadInboxDrawer}
              onPointerEnter={preloadInboxDrawer}
              variant="ghost"
            >
              Peek
            </Button>
          </Tooltip>
        ) : null}
      </div>
      <NavRow
        active={pathname === "/agents"}
        count={unread}
        countLabel={unread ? unreadRepliesLabel(unread) : ""}
        label="Agents"
        onNavigate={onNavigate}
        shortcut="g a"
        to="/agents"
      />
      <NavSection
        controls="rail-pinned-agents"
        failed={agents.isError}
        label="Pinned agents"
        name="agents"
        pending={agents.isPending}
        retry={() => agents.refetch()}
      >
        {pinnedAgents.length === 0 ? (
          <p className="text-sm text-text-muted" id="rail-pinned-agents">
            Pin an agent on the Agents page, or in its live view, to keep it here.
          </p>
        ) : (
          <ul className={LIST} id="rail-pinned-agents">
            {pinnedAgents.map((id) => (
              <PinnedAgentRow
                key={id}
                onNavigate={onNavigate}
                onUnpin={() => writePin(id, false)}
                replace={current != null}
                selected={current === id}
                sessionId={id}
                unread={agents.data?.[id]?.unread_replies ?? 0}
              />
            ))}
          </ul>
        )}
      </NavSection>
      {workspace?.shown !== true && hasOpenAgents ? (
        <NavRow label="Agent workspace" onNavigate={onNavigate} to={AGENT_WORKSPACE_PATH} />
      ) : null}
      <NavRow
        active={pathname === PRIORITIES_PATH || pathname.startsWith(`${PRIORITIES_PATH}/`)}
        count={faults}
        description="Priorities and the work under them"
        label="Priorities"
        onNavigate={onNavigate}
        to={PRIORITIES_PATH}
      />
      <NavSection
        controls="rail-pinned-issues"
        empty={pinned.isSuccess && pinned.data.length === 0}
        failed={pinned.isError}
        label="Pinned"
        name="pinned"
        next={projectRegion}
        pending={pinned.isPending}
        retry={() => pinned.refetch()}
      >
        <ul className={LIST} id="rail-pinned-issues">
          {pinned.data?.map((issue) => (
            <li key={issue.key}>
              <NavRow
                active={issue.key === issueKey}
                count={issue.open_asks}
                detail={issue.title}
                label={issue.key}
                onNavigate={onNavigate}
                status={issue.status}
                to={buildIssuePath({ key: issue.key, kind: "issue" })}
              />
            </li>
          ))}
        </ul>
      </NavSection>
      <NavSection
        controls="rail-projects"
        failed={projects.isError}
        label="Projects"
        name="projects"
        pending={projects.isPending}
        region={projectRegion}
        retry={() => projects.refetch()}
      >
        <ul className={LIST} id="rail-projects">
          {projects.data?.map((project) => {
            const name = project.name.trim();
            const key = project.key.toLowerCase();
            const same = name.toLowerCase() === key || name.toLowerCase() === `project ${key}`;
            return (
              <li key={project.key}>
                <NavRow
                  active={project.key === projectKey}
                  count={project.open_asks}
                  detail={same ? "" : name}
                  label={same ? name : project.key}
                  onNavigate={onNavigate}
                  to={buildProjectPath({ kind: "project", project: project.key })}
                />
              </li>
            );
          })}
        </ul>
      </NavSection>
      {user.kind === "user" ? (
        <NavRow
          active={pathname === "/settings"}
          label="Settings"
          onNavigate={onNavigate}
          shortcut="g s"
          to="/settings"
        />
      ) : null}
    </NavSurface>
  );
}
