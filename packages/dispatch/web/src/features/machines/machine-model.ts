import type { Agent, TmuxPlace } from "../../api/types";

/**
 * The model the machine pages draw, built from the agent list alone: `/machines` lists what
 * `machineList` returns, and `/machines/<machine>` draws what `machineGrouping` returns and
 * dates it by what `machineDrawingAge` says. All of them are pure — nothing here fetches, and
 * nothing knows React — so the page is a drawing of these values and the rules below are tested
 * without a browser.
 */

/**
 * How old the sessions a drawing is made of may be before the page says the drawing is behind.
 * Three minutes is the age of the report, not of the pane: a registration is at most 90 s old,
 * the route roster 5 s, the page's poll 15 s and the plugin's place cache 30 s, which is 140 s
 * and inside three minutes, so an older drawing is one that stopped being refreshed rather than
 * one the hops are behind on.
 */
export const DRAWING_STALE_AFTER_MS = 3 * 60_000;

/**
 * The machine a page names for a session: the label its launch named, where it named one, else
 * the host it runs on. A session pod's host is the pod's own name, new with every pod, so its
 * launch names the machine it stands for in `machine_label`.
 */
export function sessionMachine(agent: Pick<Agent, "host" | "machine_label">): string {
  return agent.machine_label ?? agent.host;
}

/** One machine on `/machines`. */
export interface MachineSummary {
  /** `sessionMachine` of each of the machine's sessions: what the pages key a machine by. */
  readonly host: string;
  readonly sessions: number;
  /** How many of those sessions reported a tmux place. */
  readonly inTmux: number;
}

/** One pane of a window, with the session drawn in it. */
export interface MachinePane {
  /** `TmuxPlace.pane_id`, carrying its `%`, which is what `parseTmuxLayout` answers too. */
  readonly paneId: string;
  readonly paneIndex: number;
  readonly zoomed: boolean;
  /** The session shown in the pane: the one heard from most recently that named it. */
  readonly session: Agent;
  /** The further sessions that named this same pane, freshest first. Two live sessions in one
   *  pane means one of them moved or ended without the registry hearing, so the page draws the
   *  freshest and says how many others name the pane rather than drawing a pane twice or
   *  picking silently. They are the sessions themselves and not a count, because the page
   *  counts every one of them in its header and so must name every one of them too. */
  readonly otherSessions: readonly Agent[];
}

export interface MachineWindow {
  readonly windowId: string;
  readonly windowIndex: number;
  readonly windowName: string;
  /**
   * The layout string to draw the window from: the one from the session in the window heard from
   * most recently that carries one. Absent when every session reporting the window dropped its
   * layout for length, and the page then lists the panes below instead of drawing them.
   */
  readonly layout?: string;
  readonly panes: readonly MachinePane[];
}

export interface MachineTmuxSession {
  readonly name: string;
  readonly windows: readonly MachineWindow[];
}

export interface MachineTmuxServer {
  /** `Agent.host` of the sessions in the server's panes. */
  readonly host: string;
  readonly socket: string;
  readonly serverPid: string;
  /** True where this machine's servers run on more than one host, as the pods under one label
   *  do, so the heading must name each server's host. */
  readonly showHost: boolean;
  /** True where another server of the same host answers on the same socket, so the heading must
   *  name the process id to tell the two apart; a socket that names one server needs no pid. */
  readonly showPid: boolean;
  readonly sessions: readonly MachineTmuxSession[];
}

/** How far behind the drawing is: its oldest row, and whether that is past the bound above. */
export interface MachineDrawingAge {
  /** The oldest `last_seen`, in epoch ms, among the sessions the drawing shows. */
  readonly oldestSeen: number;
  readonly stale: boolean;
}

/** One machine's grouping: everything the page draws that the clock has no part in. */
export interface MachineGrouping {
  readonly summary: MachineSummary;
  /** Grouped by tmux server, then by tmux session name, then by window. */
  readonly servers: readonly MachineTmuxServer[];
  /** True when no session on the machine is in tmux: the page says so rather than drawing an
   *  empty machine. */
  readonly noneInTmux: boolean;
  /**
   * True when the machine's sessions report more than one directory, which says the name is a
   * logical one covering many hosts rather than one box: a machine label is one, and `host` is
   * `ENVOY_MACHINE_ID` wherever a deployment sets it. It is a hint, not proof — one person's two
   * sessions in two repositories look the same — so the page marks the name rather than drawing
   * a different machine.
   */
  readonly sharedName: boolean;
}

/** The one sentence both machine pages say about a machine: how many sessions name it, and how
 *  many of those are in a pane. */
export function sessionCountSentence(summary: MachineSummary): string {
  const sessions = summary.sessions === 1 ? "1 session" : `${summary.sessions} sessions`;
  return `${sessions} · ${summary.inTmux} in a pane`;
}

interface PlacedSession {
  readonly agent: Agent;
  readonly place: TmuxPlace;
}

/**
 * Freshest first, ties broken on session id. Every choice this model makes between two reports
 * uses it, so each choice is total and the page does not change between two polls that carry the
 * same rows.
 */
function freshestFirst(left: Agent, right: Agent): number {
  return right.last_seen - left.last_seen || left.session_id.localeCompare(right.session_id);
}

/** `value` under `key`, in a map of groups that keeps each group in insertion order. */
function pushInto<T>(groups: Map<string, T[]>, key: string, value: T): void {
  const group = groups.get(key);
  if (group === undefined) {
    groups.set(key, [value]);
  } else {
    group.push(value);
  }
}

function groupBy<T>(rows: readonly T[], key: (row: T) => string): Map<string, T[]> {
  const groups = new Map<string, T[]>();
  for (const row of rows) {
    pushInto(groups, key(row), row);
  }
  return groups;
}

/**
 * A tmux server is the triple (host, socket, server pid), never the socket alone: a socket path
 * is reused when a server is started again, and a pane id names a pane only on the server that
 * gave it out, so panes of two servers that share a socket must not be matched to each other.
 * The pods under one machine label each run their own tmux, on the same default socket and, each
 * in a process namespace of its own, often under the same pid, so only the host tells them apart.
 * A host name and a socket path hold no NUL, so joining on one is unambiguous. The page draws
 * each server's part under this same key.
 */
export function serverKey(host: string, socket: string, serverPid: string): string {
  return `${host}\u0000${socket}\u0000${serverPid}`;
}

/**
 * The address's `?window=` value for one window: the server it is on and its id together, as
 * `<host>:<socket>:<server pid>:<window id>`.
 *
 * tmux numbers windows per server — `@0`, `@1`, … on each — so a person's own server and a
 * Legion daemon's beside it both hold a `@1`, and a bare id in the address would pick a window
 * on every server at once. One parameter still carries one window and not one per server: a
 * machine page draws every server's first window until the reader picks one, and the pick names
 * that window alone, so a reader who then picks on a second server sends the first back to its
 * first window. The address says exactly what was picked, and the back button undoes exactly
 * that. A value per server would grow with the machine and would be cut by the address's own
 * cap on a machine with many servers.
 *
 * The value is read back by `chosenWindowId`, which tests it against the prefix its own server
 * builds, so a socket path holding `/`, `,` or even `:` is never split wrongly: nothing is
 * split at all. `URLSearchParams` percent-encodes every one of those characters and gives them
 * back as they were, so the value round-trips through the address exactly.
 */
export function windowChoice(
  host: string,
  socket: string,
  serverPid: string,
  windowId: string
): string {
  return `${host}:${socket}:${serverPid}:${windowId}`;
}

/** The window `choice` names on this server, or undefined where it names another server's
 *  window or no window at all. Each server's part reads only its own choice, and a server the
 *  choice does not name draws its first window, so picking a window on one server returns every
 *  other server to its first. */
export function chosenWindowId(
  choice: string,
  host: string,
  socket: string,
  serverPid: string
): string | undefined {
  const prefix = `${host}:${socket}:${serverPid}:`;
  return choice.startsWith(prefix) && choice.length > prefix.length
    ? choice.slice(prefix.length)
    : undefined;
}

function buildWindow(
  windowId: string,
  reports: PlacedSession[],
  panes: MachinePane[]
): MachineWindow {
  const [freshest] = reports;
  const withLayout = reports.find((report) => report.place.layout !== undefined);
  return {
    layout: withLayout?.place.layout,
    panes: [...panes].sort(
      (left, right) => left.paneIndex - right.paneIndex || left.paneId.localeCompare(right.paneId)
    ),
    windowId,
    windowIndex: freshest.place.window_index,
    windowName: freshest.place.window_name,
  };
}

function buildServer(reports: PlacedSession[]): Omit<MachineTmuxServer, "showHost" | "showPid"> {
  // Every report of the group names the server the group is keyed by (`serverKey`), so the
  // first one names it for all of them.
  const { host } = reports[0].agent;
  const { server_pid: serverPid, socket } = reports[0].place;
  const freshest = [...reports].sort((left, right) => freshestFirst(left.agent, right.agent));

  // One pane holds one session. Where two named it, the freshest is drawn and the rest are
  // carried beside it.
  const panesByWindow = new Map<string, MachinePane[]>();
  for (const [paneId, named] of groupBy(freshest, (report) => report.place.pane_id)) {
    const [shown, ...others] = named;
    const pane: MachinePane = {
      otherSessions: others.map((report) => report.agent),
      paneId,
      paneIndex: shown.place.pane_index,
      session: shown.agent,
      zoomed: shown.place.zoomed,
    };
    pushInto(panesByWindow, shown.place.window_id, pane);
  }

  // A window's own fields come from every report naming it, the panes it draws from above: a
  // session whose pane another session took is still evidence of the window it sat in. A window
  // that only such reports name has no pane of its own to draw, and is left out.
  const windowsBySession = new Map<string, MachineWindow[]>();
  for (const [windowId, named] of groupBy(freshest, (report) => report.place.window_id)) {
    const panes = panesByWindow.get(windowId);
    if (panes === undefined) {
      continue;
    }
    pushInto(windowsBySession, named[0].place.session_name, buildWindow(windowId, named, panes));
  }

  const sessions = [...windowsBySession]
    .map(([name, windows]) => ({
      name,
      windows: windows.sort(
        (left, right) =>
          left.windowIndex - right.windowIndex || left.windowId.localeCompare(right.windowId)
      ),
    }))
    .sort((left, right) => left.name.localeCompare(right.name));
  return { host, serverPid, sessions, socket };
}

/**
 * How far behind the drawing `grouping` makes is, read against `now`: the oldest report it drew
 * a pane from, and whether that is past the bound above. Undefined where it drew no pane, since
 * nothing was drawn to be behind. It is apart from the grouping because it is the one part of
 * the model that follows the clock: a caller memoizing the grouping on the rows reads this on
 * every render, so the drawing goes stale while the page sits open.
 */
export function machineDrawingAge(
  grouping: Pick<MachineGrouping, "servers">,
  now: number
): MachineDrawingAge | undefined {
  let oldestSeen: number | undefined;
  for (const server of grouping.servers) {
    for (const session of server.sessions) {
      for (const window of session.windows) {
        for (const pane of window.panes) {
          if (oldestSeen === undefined || pane.session.last_seen < oldestSeen) {
            oldestSeen = pane.session.last_seen;
          }
        }
      }
    }
  }
  if (oldestSeen === undefined) {
    return undefined;
  }
  return { oldestSeen, stale: now - oldestSeen > DRAWING_STALE_AFTER_MS };
}

/** Every machine the agent list names, by name, with how many of its sessions are in tmux. */
export function machineList(agents: readonly Agent[]): MachineSummary[] {
  return [...groupBy(agents, sessionMachine)]
    .map(([machine, sessions]) => ({
      host: machine,
      inTmux: sessions.filter((agent) => agent.tmux_place !== undefined).length,
      sessions: sessions.length,
    }))
    .sort((left, right) => left.host.localeCompare(right.host));
}

/**
 * One machine's grouping: its servers, each server's tmux sessions and windows, and the counts
 * its pages say. Nothing here reads a clock, so a page rebuilds it only when the rows change.
 */
export function machineGrouping(agents: readonly Agent[], machine: string): MachineGrouping {
  const onMachine = agents.filter((agent) => sessionMachine(agent) === machine);
  const placed: PlacedSession[] = [];
  for (const agent of onMachine) {
    const place = agent.tmux_place;
    if (place !== undefined) {
      placed.push({ agent, place });
    }
  }

  const built = [
    ...groupBy(placed, (report) =>
      serverKey(report.agent.host, report.place.socket, report.place.server_pid)
    ),
  ]
    .map(([, reports]) => buildServer(reports))
    .sort(
      (left, right) =>
        left.host.localeCompare(right.host) ||
        left.socket.localeCompare(right.socket) ||
        left.serverPid.localeCompare(right.serverPid)
    );
  const onSocket = (server: Pick<MachineTmuxServer, "host" | "socket">) =>
    `${server.host}\u0000${server.socket}`;
  const bySocket = groupBy(built, onSocket);
  const showHost = new Set(built.map((server) => server.host)).size > 1;
  const servers = built.map((server) => ({
    ...server,
    showHost,
    showPid: (bySocket.get(onSocket(server))?.length ?? 0) > 1,
  }));

  return {
    noneInTmux: placed.length === 0,
    servers,
    sharedName: new Set(onMachine.map((agent) => agent.dir)).size > 1,
    summary: { host: machine, inTmux: placed.length, sessions: onMachine.length },
  };
}
