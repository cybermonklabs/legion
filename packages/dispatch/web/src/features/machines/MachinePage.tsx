import type { Agent, UserAgentStates } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { Link, useLocation } from "react-router-dom";
import { userAgentStateQuery } from "../../api/queries";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { useDrawnInstant } from "../../components/list/age";
import { relativeTimeLabel } from "../../components/list/relative-time";
import { PageHeader } from "../../components/PageHeader";
import { TruncatedText } from "../../components/TruncatedText";
import { useCappedAddressParam } from "../../lib/page-address";
import {
  inlineWarningText,
  selectedCardBg,
  selectedCardBorder,
  textMutedOnCanvas,
} from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import {
  AGENT_GROUP_LABELS,
  AGENT_GROUPS,
  type AgentGroup,
  groupAgents,
} from "../agents/agent-groups";
import { agentsAddress } from "../agents/agent-search";
import { useSessionAskCounts } from "../inbox/useInboxCount";
import { AgentName, AgentUnresponsiveNote } from "../refs/AgentName";
import { useAgentRows } from "../refs/agent-registry";
import { parseMachinePath } from "../refs/routes";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import {
  chosenWindowId,
  type MachineDrawingAge,
  type MachineGrouping,
  type MachineTmuxServer,
  type MachineWindow,
  machineDrawingAge,
  machineGrouping,
  serverKey,
  sessionCountSentence,
  windowChoice,
} from "./machine-model";
import { type PaneCounts, paneGroup, WindowDrawing } from "./WindowDrawing";

const NO_SESSION_REPORTS_IT = "No live session reports this machine, so there is nothing to draw.";
const WINDOWS_WITH_AGENTS =
  "This server shows only the windows that hold an agent: a window with no agent reports nothing.";
const DRAWING_STALE = "This drawing is stale: its oldest report is over three minutes old.";
const SHARED_NAME =
  "This machine name is one a deployment chose, not one host: its sessions report more than one directory.";

const OUTSIDE_TMUX = "Not in tmux";

interface StripWindow {
  readonly sessionName: string;
  readonly window: MachineWindow;
}

function stripWindows(server: MachineTmuxServer): StripWindow[] {
  return server.sessions.flatMap((session) =>
    session.windows.map((window) => ({ sessionName: session.name, window }))
  );
}

function outsideGroups(
  sessions: readonly Agent[],
  counts: PaneCounts,
  states: UserAgentStates,
  now: number
): Record<AgentGroup, Agent[]> {
  return groupAgents(sessions, [], counts.asksForYou, states, now);
}

function oldestReportWords(age: MachineDrawingAge | undefined, now: number): string | undefined {
  return age === undefined
    ? undefined
    : (relativeTimeLabel(new Date(age.oldestSeen), now) ?? "just now");
}

function drawnWords(
  model: MachineGrouping,
  counts: PaneCounts,
  states: UserAgentStates,
  now: number
): string {
  const age = machineDrawingAge(model, now);
  const panes = model.servers.flatMap((server) =>
    server.sessions.flatMap((session) =>
      session.windows.flatMap((window) =>
        window.panes.map((pane) => [pane.paneId, paneGroup(pane.session, counts, now)])
      )
    )
  );
  const outside = outsideGroups(model.outsideTmux, counts, states, now);
  return JSON.stringify([
    age?.stale,
    oldestReportWords(age, now),
    panes,
    AGENT_GROUPS.map((group) => outside[group].map((agent) => agent.session_id)),
  ]);
}

export function MachinePage(): ReactNode {
  const { pathname } = useLocation();
  const machine = parseMachinePath(pathname);
  if (machine === undefined) {
    return <NotFoundPage />;
  }
  return <MachineView machine={machine} />;
}

function MachineView({ machine }: { machine: string }): ReactNode {
  useDocumentTitle(`${machine} · Machines · Dispatch`);
  const { agents, error, isError, isPending } = useAgentRows();
  const [picked] = useCappedAddressParam("window");
  const sessionCounts = useSessionAskCounts().data;
  const agentState = useQuery(userAgentStateQuery()).data;
  const counts = useMemo<PaneCounts>(
    () => ({
      asksForYou: new Map(
        (sessionCounts ?? []).map((entry) => [entry.session_id, entry.waiting_on_you])
      ),
      unreadReplies: new Map(
        Object.entries(agentState ?? {}).map(([sessionId, state]) => [
          sessionId,
          state.unread_replies ?? 0,
        ])
      ),
    }),
    [agentState, sessionCounts]
  );
  const model = useMemo(() => machineGrouping(agents, machine), [agents, machine]);
  const now = useDrawnInstant((at) => drawnWords(model, counts, agentState ?? {}, at));
  const age = machineDrawingAge(model, now);

  if (isPending) return <LoadingSkeleton label="Loading machine" />;
  if (isError && agents.length === 0) {
    return <p className={dangerText}>Could not load agents: {error}</p>;
  }

  const oldest = oldestReportWords(age, now);
  const agentsLink = agentsAddress({ machines: [machine] });

  return (
    <section aria-label={`Machine ${machine}`} data-machine={machine} data-testid="machine-page">
      <PageHeader back={{ to: "/agents?by=machine", words: "Agents by machine" }} title={machine}>
        <p className={`mt-1 flex flex-wrap items-center gap-2 text-sm ${textMutedOnCanvas}`}>
          <span>{sessionCountSentence(model.summary)}</span>
          {agentsLink === null ? null : (
            <Link className={`${linkText} ${linkHoverText}`} to={agentsLink}>
              Agents on this machine
            </Link>
          )}
        </p>
      </PageHeader>
      {model.sharedName ? (
        <p className={`mb-3 text-sm ${textSecondaryOnCanvas}`} data-testid="machine-shared-name">
          {SHARED_NAME}
        </p>
      ) : null}
      {age === undefined ? null : (
        <p className={`mb-3 text-sm ${textMutedOnCanvas}`} data-testid="machine-drawing-age">
          Oldest report drawn: {oldest}.
        </p>
      )}
      {age?.stale === true ? (
        <p className={`mb-3 text-sm ${inlineWarningText}`} data-testid="machine-drawing-stale">
          {DRAWING_STALE}
        </p>
      ) : null}
      {model.summary.sessions === 0 ? (
        <p className={`text-sm ${textSecondaryOnCanvas}`} data-testid="machine-unknown">
          {NO_SESSION_REPORTS_IT}
        </p>
      ) : (
        <div className="space-y-4">
          {model.servers.map((server) => (
            <ServerPart
              counts={counts}
              key={serverKey(server)}
              now={now}
              picked={picked}
              server={server}
            />
          ))}
          {model.outsideTmux.length === 0 ? null : (
            <OutsideTmuxPart
              counts={counts}
              now={now}
              sessions={model.outsideTmux}
              states={agentState ?? {}}
            />
          )}
        </div>
      )}
    </section>
  );
}

function OutsideTmuxPart({
  counts,
  now,
  sessions,
  states,
}: {
  counts: PaneCounts;
  now: number;
  sessions: readonly Agent[];
  states: UserAgentStates;
}): ReactNode {
  const grouped = outsideGroups(sessions, counts, states, now);
  return (
    <section
      aria-label={OUTSIDE_TMUX}
      className={`border-t pt-3 ${borderDefault}`}
      data-testid="machine-outside-tmux"
    >
      <h2 className={`text-sm font-semibold ${textPrimaryOnCanvas}`}>{OUTSIDE_TMUX}</h2>
      <ul className="mt-2 space-y-1">
        {AGENT_GROUPS.flatMap((group) =>
          grouped[group].map((agent) => (
            <li
              className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-sm"
              data-agent={agent.session_id}
              data-testid="machine-outside-session"
              key={agent.session_id}
            >
              <AgentName sessionId={agent.session_id} storedTitle={agent.title} />
              <span
                className={`text-xs ${textMutedOnCanvas}`}
                data-state={group}
                data-testid="machine-outside-session-state"
              >
                {AGENT_GROUP_LABELS[group]}
              </span>
              <AgentUnresponsiveNote
                lastSeen={agent.last_seen}
                state={agent.state === "unresponsive" ? "unresponsive" : "running"}
              />
            </li>
          ))
        )}
      </ul>
    </section>
  );
}

function ServerPart({
  counts,
  now,
  picked,
  server,
}: {
  counts: PaneCounts;
  now: number;
  picked: string;
  server: MachineTmuxServer;
}): ReactNode {
  const windows = stripWindows(server);
  const chosen = chosenWindowId(picked, server);
  const drawn = windows.find((entry) => entry.window.windowId === chosen) ?? windows[0];
  const hostPart = server.showHost ? `${server.host} · ` : "";

  return (
    <section
      aria-label={`tmux server ${hostPart}${server.socket}`}
      className={`border-t pt-3 ${borderDefault}`}
      data-server-pid={server.serverPid}
      data-socket={server.socket}
      data-testid="machine-server"
    >
      <h2 className={`min-w-0 break-words text-sm font-semibold ${textPrimaryOnCanvas}`}>
        {hostPart}
        {server.socket}
        {server.showPid ? ` · pid ${server.serverPid}` : ""}
      </h2>
      <p className={`mt-1 text-xs ${textMutedOnCanvas}`} data-testid="machine-windows-with-agents">
        {WINDOWS_WITH_AGENTS}
      </p>
      <ul className="mt-2 mb-3 flex flex-wrap items-center gap-2" data-testid="window-strip">
        {windows.map((entry) => {
          const current = entry.window.windowId === drawn?.window.windowId;
          return (
            <li className="min-w-0 max-w-full" key={entry.window.windowId}>
              {}
              <Link
                className={`block max-w-full truncate rounded-lg border px-2 py-1 text-xs ${
                  current
                    ? `${selectedCardBorder} ${selectedCardBg} ${textPrimaryOnCanvas}`
                    : `${borderDefault} ${textSecondaryOnCanvas}`
                }`}
                data-picked={current ? "true" : "false"}
                data-testid="window-pick"
                data-window={entry.window.windowId}
                title={`${entry.sessionName}:${entry.window.windowIndex} ${entry.window.windowName}`}
                to={`?${new URLSearchParams({
                  window: windowChoice(server, entry.window.windowId),
                })}`}
              >
                <TruncatedText>
                  {entry.sessionName}:{entry.window.windowIndex} {entry.window.windowName}
                </TruncatedText>
              </Link>
            </li>
          );
        })}
      </ul>
      {drawn === undefined ? null : (
        <WindowDrawing counts={counts} now={now} window={drawn.window} />
      )}
    </section>
  );
}
