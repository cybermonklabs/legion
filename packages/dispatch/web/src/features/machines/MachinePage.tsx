import { Row, RowGrid, RowWords } from "@legion/design";
import { TruncatedText } from "@legion/design/components/TruncatedText";
import {
  inlineWarningText,
  selectedCardBg,
  selectedCardBorder,
  textMutedOnCanvas,
} from "@legion/design/theme/classes";
import {
  borderDefault,
  dangerText,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "@legion/design/theme/shell-classes";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { Link, useLocation } from "react-router-dom";
import { inboxQuery, userAgentStateQuery, whoAmIQuery } from "../../api/queries";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { useCappedAddressParam } from "../../lib/page-address";
import { agentsAddress } from "../agents/agent-search";
import { tallyBySession } from "../agents/ask-tally";
import { useAgents } from "../conversation/useAgents";
import { waitingOnYou } from "../inbox/BlockedOnYou";
import { relativeTimeLabel } from "../refs/relative-time";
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
 * with a strip of its windows and one of them drawn. The page says what it cannot know, because
 * each session reports only its own pane and its own window (dispatch://INFRA-883's spec): a
 * machine with no session in tmux, a server's windows that hold no agent, how old the reports
 * are, and what a machine name is.
 */

/** What the page says about what it does not know. Each sentence is one line of the page, named
 *  by the `data-testid` it is drawn under, so a browser check reads it where it is said. */
const NO_SESSION_REPORTS_IT = "No live session reports this machine, so there is nothing to draw.";
const NONE_IN_TMUX = "No session on this machine is in tmux, so there is no layout to draw.";
const WINDOWS_WITH_AGENTS =
  "This server shows only the windows that hold an agent: a window with no agent reports nothing.";
const DRAWING_STALE = "This drawing is stale: its oldest report is over three minutes old.";
const SHARED_NAME =
  "This machine name is one a deployment chose, not one host: its sessions report more than one directory.";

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
  const host = parseMachinePath(pathname);
  if (host === undefined) {
    return <NotFoundPage />;
  }
  return <MachineView host={host} />;
}

function MachineView({ host }: { host: string }): ReactNode {
  useDocumentTitle(`${host} · Machines · Dispatch`);
  const { agents, error, isError, isPending } = useAgents(true, true);
  // The picked window rides the address (`?window=<socket>:<pid>:<window id>`), so the picker
  // is a link, the back button means something across a window change, and one window is
  // deep-linkable. The server is in the value because tmux numbers windows per server, so a
  // bare `@1` would name a window on every server of the machine at once (`windowChoice`).
  const [picked] = useCappedAddressParam("window");
  // What the viewer is owed, read once for the page from the two queries the shell already
  // makes - never once per pane - so a pane that needs them reads `needs-you`, the first of
  // the four states, and the page adds no request of its own.
  const inbox = useQuery(inboxQuery());
  // Until `/auth/whoami` answers, no question is counted as the reader's.
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const agentState = useQuery(userAgentStateQuery()).data;
  const counts = useMemo<PaneCounts>(
    () => ({
      asksForYou: tallyBySession(waitingOnYou(inbox.data ?? [], viewer)),
      unreadReplies: new Map(
        Object.entries(agentState ?? {}).map(([sessionId, state]) => [
          sessionId,
          state.unread_replies ?? 0,
        ])
      ),
    }),
    [agentState, inbox.data, viewer]
  );
  // The grouping is the registry's alone, so it is rebuilt only when the rows change; the
  // drawing's age is this render's clock, so it goes on ageing while the page sits open.
  const model = useMemo(() => machineGrouping(agents, host), [agents, host]);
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
  // The Agents page narrowed to this host, written by that page's own address grammar
  // (`agentsAddress`), which carries a host's name whole at any length. It answers no link only
  // for a narrowing it cannot carry, an empty name among them, and then none is drawn.
  const agentsLink = agentsAddress({ machines: [host] });

  return (
    <section aria-label={`Machine ${host}`} data-machine={host} data-testid="machine-page">
      <header className={`mb-6 border-b pb-4 ${borderDefault}`}>
        <Link className={`type-body ${linkText} ${linkHoverText}`} to="/machines">
          ← Machines
        </Link>
        <h1 className={`mt-1 min-w-0 break-words type-title tracking-tight ${textPrimaryOnCanvas}`}>
          {host}
        </h1>
        <p className={`mt-1 flex flex-wrap items-center gap-2 type-body ${textMutedOnCanvas}`}>
          <span>{sessionCountSentence(model.summary)}</span>
          {agentsLink === null ? null : (
            <Link className={`${linkText} ${linkHoverText}`} to={agentsLink}>
              Agents on this machine
            </Link>
          )}
        </p>
      </header>
      {model.sharedName ? (
        <p className={`mb-3 type-body ${textSecondaryOnCanvas}`} data-testid="machine-shared-name">
          {SHARED_NAME}
        </p>
      ) : null}
      {age === undefined ? null : (
        <p className={`mb-3 type-body ${textMutedOnCanvas}`} data-testid="machine-drawing-age">
          Oldest report drawn: {oldest}.
        </p>
      )}
      {age?.stale === true ? (
        <p className={`mb-3 type-body ${inlineWarningText}`} data-testid="machine-drawing-stale">
          {DRAWING_STALE}
        </p>
      ) : null}
      {model.summary.sessions === 0 ? (
        <p className={`type-body ${textSecondaryOnCanvas}`} data-testid="machine-unknown">
          {NO_SESSION_REPORTS_IT}
        </p>
      ) : model.noneInTmux ? (
        <p className={`type-body ${textSecondaryOnCanvas}`} data-testid="machine-none-in-tmux">
          {NONE_IN_TMUX}
        </p>
      ) : (
        <div className="space-y-6">
          {model.servers.map((server) => (
            <ServerPart
              counts={counts}
              key={serverKey(server.socket, server.serverPid)}
              now={now}
              picked={picked}
              server={server}
            />
          ))}
        </div>
      )}
    </section>
  );
}

/**
 * One tmux server of the machine. Its groups, in this order, each on a line of its own: Heading
 * (the socket, and its pid when two servers share it), the note on which windows have agents,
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
  const chosen = chosenWindowId(picked, server.socket, server.serverPid);
  const drawn = windows.find((entry) => entry.window.windowId === chosen) ?? windows[0];

  // No box around the drawing: a border or a padding of the server's own would take the
  // drawing's width off the page's, and R6 holds the drawing to the width of the page.
  return (
    <section
      aria-label={`tmux server ${server.socket}`}
      className={`border-t pt-3 ${borderDefault}`}
      data-server-pid={server.serverPid}
      data-socket={server.socket}
      data-testid="machine-server"
    >
      <Row>
        <RowGrid>
          <RowWords>
            <h2 className={`min-w-0 break-words type-body font-semibold ${textPrimaryOnCanvas}`}>
              {server.socket}
              {server.showPid ? ` · pid ${server.serverPid}` : ""}
            </h2>
          </RowWords>
        </RowGrid>
        <p
          className={`mt-1 type-meta ${textMutedOnCanvas}`}
          data-testid="machine-windows-with-agents"
        >
          {WINDOWS_WITH_AGENTS}
        </p>
      </Row>
      <ul className="mt-2 mb-3 flex flex-wrap items-center gap-2" data-testid="window-strip">
        {windows.map((entry) => {
          const current = entry.window.windowId === drawn?.window.windowId;
          return (
            <li className="min-w-0 max-w-full" key={entry.window.windowId}>
              {/* `max-w-full` bounds the pick below 1280 px too. Where a pointer of the device
                  is coarse, `styles.css` makes the link an inline-flex box that `block` does
                  not override. */}
              <Link
                className={`block max-w-full truncate rounded-control border px-2 py-1 type-meta ${
                  current
                    ? `${selectedCardBorder} ${selectedCardBg} ${textPrimaryOnCanvas}`
                    : `${borderDefault} ${textSecondaryOnCanvas}`
                }`}
                data-picked={current ? "true" : "false"}
                data-testid="window-pick"
                data-window={entry.window.windowId}
                title={`${entry.sessionName}:${entry.window.windowIndex} ${entry.window.windowName}`}
                to={`?${new URLSearchParams({
                  window: windowChoice(server.socket, server.serverPid, entry.window.windowId),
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
