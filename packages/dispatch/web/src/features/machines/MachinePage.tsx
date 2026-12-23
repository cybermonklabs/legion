import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { Link, useLocation } from "react-router-dom";

import { userAgentStateQuery } from "../../api/queries";
import type { Agent, UserAgentStates } from "../../api/types";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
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
import { AGENT_GROUP_LABELS, AGENT_GROUPS, groupAgents } from "../agents/agent-groups";
import { agentsAddress } from "../agents/agent-search";
import { useSessionAskCounts } from "../inbox/useInboxCount";
import { AgentName, AgentUnresponsiveNote } from "../refs/AgentName";
import { useAgentRows } from "../refs/agent-registry";
import { relativeTimeLabel } from "../refs/relative-time";
import { Timestamp } from "../refs/Timestamp";
import { parseMachinePath } from "../refs/routes";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import {
  chosenWindowId,
  type MachineTmuxServer,
  type MachineWindow,
  machineDrawingAge,
  machineGrouping,
  serverKey,
  sessionCountSentence,
  windowChoice,
} from "./machine-model";
import { type PaneCounts, WindowDrawing } from "./WindowDrawing";

/**
 * One machine's tmux layout, drawn from the agent registry alone: one part per tmux server, each
 * with a strip of its windows and one of them drawn, and a list of the sessions that are in no
 * pane. The page says what it cannot know, because each session reports only its own pane and
 * its own window: a server's windows that hold no agent, how old the reports are, and what a
 * machine name is.
 */

/** What the page says about what it does not know. Each sentence is one line of the page, named
 *  by the `data-testid` it is drawn under, so a browser check reads it where it is said. */
const NO_SESSION_REPORTS_IT = "No live session reports this machine, so there is nothing to draw.";
const WINDOWS_WITH_AGENTS =
  "This server shows only the windows that hold an agent: a window with no agent reports nothing.";
const DRAWING_STALE = "This drawing is stale: its oldest report is over three minutes old.";
const SHARED_NAME =
  "This machine name is one a deployment chose, not one host: its sessions report more than one directory.";

const OUTSIDE_TMUX = "Not in tmux";

/** One window of a server's strip: the tmux session holding it, and the window itself. */
interface StripWindow {
  readonly sessionName: string;
  readonly window: MachineWindow;
}

/** Every window of a server, in tmux-session order and then window-index order, as the model
 *  sorted them. */
function stripWindows(server: MachineTmuxServer): StripWindow[] {
  return server.sessions.flatMap((session) =>
    session.windows.map((window) => ({ sessionName: session.name, window }))
  );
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
  // The picked window rides the address (`?window=<host>:<socket>:<pid>:<window id>`), so the
  // picker is a link, the back button means something across a window change, and one window is
  // deep-linkable. The server is in the value because tmux numbers windows per server, so a
  // bare `@1` would name a window on every server of the machine at once (`windowChoice`).
  const [picked] = useCappedAddressParam("window");
  // What the viewer is owed, read once for the page - never once per pane - so a pane that needs
  // them reads `needs-you`, the first of the four states: each session's asks waiting on the
  // reader, from the by-session count read (`useSessionAskCounts`), and its unread replies, from
  // the agent state the shell already reads.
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
  // The grouping is the registry's alone, so it is rebuilt only when the rows change; the
  // drawing's age is this render's clock, so it goes on ageing while the page sits open.
  const model = useMemo(() => machineGrouping(agents, machine), [agents, machine]);
  const now = Date.now();
  const age = machineDrawingAge(model, now);

  if (isPending) return <LoadingSkeleton label="Loading machine" />;
  if (isError && agents.length === 0) {
    return <p className={dangerText}>Could not load agents: {error}</p>;
  }

  const oldest =
    age === undefined
      ? undefined
      : (relativeTimeLabel(new Date(age.oldestSeen), now) ?? "just now");
  // The Agents page narrowed to this machine, written by that page's own address grammar
  // (`agentsAddress`), which carries a machine's name whole at any length. It answers no link
  // only for a narrowing it cannot carry, an empty name among them, and then none is drawn.
  const agentsLink = agentsAddress({ machines: [machine] });

  return (
    <section aria-label={`Machine ${machine}`} data-machine={machine} data-testid="machine-page">
      <header className={`mb-5 border-b pb-4 ${borderDefault}`}>
        <Link className={`text-sm ${linkText} ${linkHoverText}`} to="/machines">
          ← Machines
        </Link>
        <h1
          className={`mt-1 min-w-0 break-words text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}
        >
          {machine}
        </h1>
        <p className={`mt-1 flex flex-wrap items-center gap-2 text-sm ${textMutedOnCanvas}`}>
          <span>{sessionCountSentence(model.summary)}</span>
          {agentsLink === null ? null : (
            <Link className={`${linkText} ${linkHoverText}`} to={agentsLink}>
              Agents on this machine
            </Link>
          )}
        </p>
      </header>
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
        <div className="space-y-5">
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

/** The sessions no server draws, grouped and ordered as the Agents page lists them. */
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
  const grouped = groupAgents(sessions, [], counts.asksForYou, states, now);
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
                data-state={agent.suspended_since ? "suspended" : group}
                data-testid="machine-outside-session-state"
              >
                {agent.suspended_since ? (
                  <>
                    Suspended since <Timestamp at={agent.suspended_since} />
                  </>
                ) : (
                  AGENT_GROUP_LABELS[group]
                )}
              </span>
              {agent.suspended_since ? null : (
                <AgentUnresponsiveNote
                  lastSeen={agent.last_seen}
                  state={agent.state === "unresponsive" ? "unresponsive" : "running"}
                />
              )}
            </li>
          ))
        )}
      </ul>
    </section>
  );
}

/**
 * One tmux server of the machine. Its groups, in this order, each on a line of its own: Heading
 * (the socket, its host when the machine's servers run on more than one, and its pid when two
 * servers of one host share the socket), the note on which windows have agents,
 * Windows (the window navigation) and the drawn window. In Windows every window is a pick of its
 * own, and the strip wraps onto as many lines as the windows need: nothing scrolls sideways, so
 * every window stays in sight and one press away at any width. A window's name that is wider than
 * the strip shortens to an ellipsis inside its own pick, with the whole name as the pick's title.
 */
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
  // Each part reads only the choice that names its own server: an absent one, or one naming
  // another server or a window this server does not hold, draws this server's first window, so
  // every server draws one whichever window the address names.
  const chosen = chosenWindowId(picked, server);
  const drawn = windows.find((entry) => entry.window.windowId === chosen) ?? windows[0];
  const hostPart = server.showHost ? `${server.host} · ` : "";

  // No box around the drawing: a border or a padding of the server's own would take the
  // drawing's width off the page's, and R6 holds the drawing to the width of the page.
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
              {/* `max-w-full` bounds the pick below 1280 px too. Where a pointer of the device
                  is coarse, `styles.css` makes the link an inline-flex box that `block` does
                  not override. */}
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
