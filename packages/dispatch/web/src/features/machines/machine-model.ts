import type { Agent, TmuxPlace } from "@legion/contracts";
import { sessionMachine } from "../refs/session-machine";

export const DRAWING_STALE_AFTER_MS = 3 * 60_000;

export interface MachineSummary {
  readonly machine: string;
  readonly sessions: number;
  readonly inTmux: number;
}

export interface MachinePane {
  readonly paneId: string;
  readonly paneIndex: number;
  readonly zoomed: boolean;
  readonly session: Agent;
  readonly otherSessions: readonly Agent[];
}

export interface MachineWindow {
  readonly windowId: string;
  readonly windowIndex: number;
  readonly windowName: string;
  readonly layout?: string;
  readonly panes: readonly MachinePane[];
}

export interface MachineTmuxSession {
  readonly name: string;
  readonly windows: readonly MachineWindow[];
}

export interface MachineTmuxServer {
  readonly host: string;
  readonly socket: string;
  readonly serverPid: string;
  readonly showHost: boolean;
  readonly showPid: boolean;
  readonly sessions: readonly MachineTmuxSession[];
}

export type TmuxServerIdentity = Pick<MachineTmuxServer, "host" | "serverPid" | "socket">;

export interface MachineDrawingAge {
  readonly oldestSeen: number;
  readonly stale: boolean;
}

export interface MachineGrouping {
  readonly summary: MachineSummary;
  readonly servers: readonly MachineTmuxServer[];
  readonly outsideTmux: readonly Agent[];
  readonly sharedName: boolean;
}

export function sessionCountSentence(summary: MachineSummary): string {
  const sessions = summary.sessions === 1 ? "1 session" : `${summary.sessions} sessions`;
  return `${sessions} · ${summary.inTmux} in a pane`;
}

interface PlacedSession {
  readonly agent: Agent;
  readonly place: TmuxPlace;
}

function freshestFirst(left: Agent, right: Agent): number {
  return right.last_seen - left.last_seen || left.session_id.localeCompare(right.session_id);
}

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

export function serverKey(server: TmuxServerIdentity): string {
  return `${server.host}\u0000${server.socket}\u0000${server.serverPid}`;
}

export function windowChoice(server: TmuxServerIdentity, windowId: string): string {
  const parts = [server.host, server.socket, server.serverPid].map(encodeURIComponent);
  return `${parts.join(":")}:${windowId}`;
}

export function chosenWindowId(choice: string, server: TmuxServerIdentity): string | undefined {
  const prefix = windowChoice(server, "");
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
  const { host } = reports[0].agent;
  const { server_pid: serverPid, socket } = reports[0].place;
  const freshest = [...reports].sort((left, right) => freshestFirst(left.agent, right.agent));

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

export function machineList(agents: readonly Agent[]): MachineSummary[] {
  return [...groupBy(agents, sessionMachine)]
    .map(([machine, sessions]) => ({
      inTmux: sessions.filter((agent) => agent.tmux_place !== undefined).length,
      machine,
      sessions: sessions.length,
    }))
    .sort((left, right) => left.machine.localeCompare(right.machine));
}

export function machineGrouping(agents: readonly Agent[], machine: string): MachineGrouping {
  const onMachine = agents.filter((agent) => sessionMachine(agent) === machine);
  const placed: PlacedSession[] = [];
  const outsideTmux: Agent[] = [];
  for (const agent of onMachine) {
    const place = agent.tmux_place;
    if (place === undefined) {
      outsideTmux.push(agent);
    } else {
      placed.push({ agent, place });
    }
  }

  const built = [
    ...groupBy(placed, ({ agent, place }) =>
      serverKey({ host: agent.host, serverPid: place.server_pid, socket: place.socket })
    ),
  ]
    .map(([, reports]) => buildServer(reports))
    .sort(
      (left, right) =>
        left.host.localeCompare(right.host) ||
        left.socket.localeCompare(right.socket) ||
        left.serverPid.localeCompare(right.serverPid)
    );
  const showHost = new Set(built.map((server) => server.host)).size > 1;
  const servers = built.map((server) => ({
    ...server,
    showHost,
    showPid: built.some(
      (other) => other !== server && other.host === server.host && other.socket === server.socket
    ),
  }));

  return {
    outsideTmux,
    servers,
    sharedName:
      new Set(onMachine.flatMap((agent) => (agent.dir === "" ? [] : [agent.dir]))).size > 1,
    summary: { inTmux: placed.length, machine, sessions: onMachine.length },
  };
}
