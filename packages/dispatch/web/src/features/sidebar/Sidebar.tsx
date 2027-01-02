import type { Project } from "@legion/contracts";
import { Button, CONTROL_GAP, CONTROL_ROW, IconButton } from "@legion/design/ui";
import { DeferredTooltip as Tooltip } from "@legion/design/ui/deferred-tooltip";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useRef, useSyncExternalStore } from "react";
import { useLocation } from "react-router-dom";
import { api } from "../../api/client";
import {
  prioritySummaryQuery,
  projectsQuery,
  type SignedInUser,
  userAgentStateQuery,
} from "../../api/queries";
import { heldPress } from "../../components/held-press";
import { useActionKeys } from "../../hooks/keymap";
import { AGENT_WORKSPACE_PATH, PRIORITY_ISSUES_PATH } from "../../lib/app-route-paths";
import { useLiveViews } from "../agent-view/live-views";
import { useAgentPinWrite, usePinnedAgents } from "../agents/pins";
import { unreadRepliesLabel } from "../agents/unread";
import { useThreadsHere } from "../conversation-tree/tree-here";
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
} from "../refs/page-routes";
import { AgentWorkspaceNavigation } from "../refs/WorkspaceLink";
import { NavCount } from "./NavCount";
import { NavRow, NavSurface } from "./NavRow";
import { NavSection } from "./NavSection";
import { NAV_CORNER, NAV_ROWS } from "./nav-look";

const PEEK =
  "absolute inset-y-0 right-0 flex items-center opacity-0 group-focus-within/peek:opacity-100 group-hover/peek:opacity-100 any-pointer-coarse:static any-pointer-coarse:opacity-100";

function projectWords(projects: readonly Project[]) {
  const named = new Map<string, number>();
  const tidy = (words: string) => words.trim().replace(/\s+/gu, " ");
  const same = (words: string) => tidy(words).toLowerCase();
  for (const { name } of projects) named.set(same(name), (named.get(same(name)) ?? 0) + 1);
  return ({ key, name }: Project) => {
    const label = tidy(name);
    if (label === "") return { label: key };
    return {
      label,
      projectKey: (named.get(same(name)) ?? 0) > 1 ? key : "",
      tooltip: same(name) === same(key) ? label : `${label} · ${key}`,
    };
  };
}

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
  const name = useAgentText(sessionId).sessionText(sessionId, undefined);
  return (
    <li className={`flex min-w-0 flex-wrap items-center ${CONTROL_GAP}`}>
      <NavRow
        active={selected}
        agent={sessionId}
        label={name}
        onNavigate={onNavigate}
        replace={replace}
        to={buildAgentLivePath({ left: sessionId, right: null })}
      />
      {unread > 0 ? (
        <span title={unreadRepliesLabel(unread)}>
          <NavCount value={unread} />
        </span>
      ) : null}
      <Tooltip label={`Unpin ${name} from the sidebar`} shortcut="Enter">
        <IconButton
          filled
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
  user: SignedInUser;
}): ReactNode {
  const { pathname, search } = useLocation();
  const pinned = useQuery({
    queryKey: ["issues", "pinned"],
    queryFn: () => api.listIssues({ pinned: true }),
  });
  const projects = useQuery(projectsQuery());
  const projectRegion = useRef<HTMLElement>(null);
  const wordsOf = projectWords(projects.data ?? []);
  const summary = useQuery(prioritySummaryQuery());
  const priorities = summary.data;
  const faults =
    priorities && !priorities.empty
      ? priorities.work_under_no_priority.count + priorities.priority_work_parked.count
      : undefined;
  const agents = useQuery(userAgentStateQuery());
  const pinnedAgents = usePinnedAgents();
  const writePin = useAgentPinWrite();
  const workspace = useContext(AgentWorkspaceNavigation);
  const views = useLiveViews();
  const hasOpenAgents = useSyncExternalStore(
    views.subscribe,
    () => views.opened(user.login).length > 0
  );
  const current = workspace?.activeSession;
  const issueKey = useThreadsHere(pathname, search).unknownToShell
    ? undefined
    : parseIssuePath(pathname)?.key;
  const projectKey = parseProjectPath(pathname)?.project;
  const { count, pending } = useDrawnInboxCount();
  const preview = useIssuePageChoice()[0] === "outline";
  const peek = routeIsInbox(pathname) ? undefined : onOpenInboxDrawer;
  const hideKey = useActionKeys("global.toggle-sidebar")[0] ?? "";
  const inboxKey = useActionKeys("global.go-inbox")[0] ?? "";
  const peekKey = useActionKeys("global.inbox-drawer")[0] ?? "";
  const agentsKey = useActionKeys("global.go-agents")[0] ?? "";
  const settingsKey = useActionKeys("global.go-settings")[0] ?? "";
  return (
    <NavSurface>
      {onHide ? (
        <div className={`absolute ${NAV_CORNER}`}>
          <Tooltip label="Hide sidebar" shortcut={hideKey}>
            <IconButton icon="chevron-left" label="Hide sidebar" onClick={onHide} />
          </Tooltip>
        </div>
      ) : null}
      <div className={NAV_ROWS}>
        <div className={`${CONTROL_ROW} ${peek ? "group/peek" : ""} relative min-w-0`}>
          <NavRow
            active={routeIsInbox(pathname)}
            attention
            count={count || undefined}
            icon="inbox"
            label="Inbox"
            onNavigate={onNavigate}
            pending={pending}
            shortcut={inboxKey}
            to="/"
          />
          {peek ? (
            <div className={PEEK}>
              <Tooltip label="Peek at the inbox without leaving this page" shortcut={peekKey}>
                <Button
                  aria-label="Peek at the inbox without leaving this page"
                  onClick={peek}
                  onFocus={preloadInboxDrawer}
                  onPointerEnter={preloadInboxDrawer}
                  variant="plain"
                >
                  Peek
                </Button>
              </Tooltip>
            </div>
          ) : null}
        </div>
        <NavRow
          active={pathname === "/agents"}
          icon="agents"
          label="Agents"
          onNavigate={onNavigate}
          shortcut={agentsKey}
          to="/agents"
        />
      </div>
      <NavSection controls="rail-pinned-agents" label="Pinned agents" name="agents" read={agents}>
        {pinnedAgents.length === 0 ? (
          <p className="px-2 text-sm text-text-muted" id="rail-pinned-agents">
            Pin an agent on the Agents page, or in its live view, to keep it here.
          </p>
        ) : (
          <ul className={NAV_ROWS} id="rail-pinned-agents">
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
      <div className={NAV_ROWS}>
        {workspace?.shown !== true && hasOpenAgents ? (
          <NavRow
            icon="rows"
            label="Agent workspace"
            onNavigate={onNavigate}
            to={AGENT_WORKSPACE_PATH}
          />
        ) : null}
        <NavRow
          active={pathname === PRIORITIES_PATH || pathname.startsWith(`${PRIORITIES_PATH}/`)}
          count={faults}
          description="Priorities and the work under them"
          icon="priorities"
          label="Priorities"
          onNavigate={onNavigate}
          to={PRIORITIES_PATH}
        />
        {preview ? (
          <NavRow
            active={pathname === PRIORITY_ISSUES_PATH}
            description="A trial: the issues labelled priority, with their milestones"
            icon="rows"
            label="Priority issues"
            onNavigate={onNavigate}
            to={PRIORITY_ISSUES_PATH}
          />
        ) : null}
      </div>
      <NavSection
        controls="rail-pinned-issues"
        empty={pinned.isSuccess && pinned.data.length === 0}
        label="Pinned"
        name="pinned"
        next={projectRegion}
        read={pinned}
      >
        <ul className={NAV_ROWS} id="rail-pinned-issues">
          {pinned.data?.map((issue) => (
            <li key={issue.key}>
              <NavRow
                active={issue.key === issueKey}
                count={issue.open_asks || undefined}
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
        label="Projects"
        name="projects"
        read={projects}
        region={projectRegion}
      >
        <ul className={NAV_ROWS} id="rail-projects">
          {projects.data?.map((project) => (
            <li key={project.key}>
              <NavRow
                active={project.key === projectKey}
                count={project.open_asks || undefined}
                onNavigate={onNavigate}
                to={buildProjectPath({ kind: "project", project: project.key })}
                {...wordsOf(project)}
              />
            </li>
          ))}
        </ul>
      </NavSection>
      {user.kind === "user" ? (
        <NavRow
          active={pathname === "/settings"}
          icon="settings"
          label="Settings"
          onNavigate={onNavigate}
          shortcut={settingsKey}
          to="/settings"
        />
      ) : null}
    </NavSurface>
  );
}
