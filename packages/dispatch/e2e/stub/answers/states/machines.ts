/** States of `e2e/machines.stub.e2e.ts`: the sessions the fake Envoy lists, which
 *  `GET /api/v1/agents` answers with each session's tmux place unchanged and the machine pages
 *  draw. Neither state makes anything in Dispatch's database; each is the file's own seed, the
 *  one `setLiveSessions` of its sessions through the fake Envoy's fixture route.
 *
 *  `machines` holds the five machines every row but one reads: one whose sessions are all
 *  outside tmux, one whose name two directories share, the one the width row measures, the one
 *  holding a pane its drawn layout does not name, and the one running two tmux servers.
 *  `machines-one` holds `machine-sessions.ts#drawnMachineSessions` and no other machine, for the
 *  rows that count the machines list and walk a drawn machine's controls.
 *
 *  Every session is made by `e2e/machine-sessions.ts`, from the layouts, places and ids the
 *  real-stack rows seed, and the stubbed rows measure each drawing against that module's cells,
 *  so a state draws the layouts the rows assert. That module loads no Playwright, which this one
 *  may not (plan D1). The session ids are the seed's own, so the ids the value test makes are
 *  the fixed ones. */
import type { TmuxPlace } from "../../../../web/src/api/types";
import {
  DAEMON_SOCKET,
  DRAW_HOST,
  drawnMachineSessions,
  honestyIds,
  lonePlace,
  machineSession,
  onePaneLayout,
  type SeededSession,
  tmuxPlace,
  WIDTH_HOST,
  widthMachineSessions,
} from "../../../machine-sessions";
import { defineState } from "../types";

/** `machine-sessions.ts#FOUR_PANE_LAYOUT` with its lower right pane split in two, as the
 *  session in the new pane `%7` reports it (`machines.stub.e2e.ts`'s undrawn machine). */
const FIVE_PANE_LAYOUT =
  "c8d2,200x50,0,0[200x24,0,0{100x24,0,0,0,99x24,101,0,1}," +
  "200x25,0,25{100x25,0,25,2,99x25,101,25[99x12,101,25,3,99x12,101,38,7]}]";

/** One session the fake Envoy lists, as the inventory reads it: heard from `age` milliseconds
 *  before the state is made, in the pane `place` or in none. */
export interface MachineSession {
  readonly id: string;
  readonly title: string;
  readonly host: string;
  readonly dir?: string;
  readonly place?: TmuxPlace;
  readonly age: number;
}

/** The sessions `sessions` makes, each with its age rather than the moment it was heard from.
 *  Any moment serves to make them at: a session's age is the same from every one. */
function aged(sessions: (now: number) => readonly SeededSession[]): readonly MachineSession[] {
  const now = 0;
  return sessions(now).map((session) => ({
    id: session.session_id,
    title: session.title,
    host: session.host,
    dir: session.dir,
    place: session.tmux_place,
    age: now - session.last_seen,
  }));
}

const CLUSTER_HOST = "cluster-pool";
const SHARED_NAME_HOST = "legion-infra";
const UNDRAWN_HOST = "example-host-split";
const REPEATED_HOST = "sand-twoservers";

const MACHINES_IDS = {
  kubeOne: honestyIds.kubeOne,
  kubeTwo: honestyIds.kubeTwo,
  elsewhere: honestyIds.elsewhere,
  here: honestyIds.here,
  sharedReviewer: honestyIds.reviewer,
  undrawnPlanner: "019a1d11-0000-7000-8000-000000000001",
  undrawnBuilder: "019a1d11-0000-7000-8000-000000000002",
  undrawnTester: "019a1d11-0000-7000-8000-000000000003",
  undrawnReviewer: "019a1d11-0000-7000-8000-000000000004",
  undrawnSplit: "019a1d11-0000-7000-8000-000000000005",
  repeatedShell: "019a1e11-0000-7000-8000-000000000001",
  repeatedEditor: "019a1e11-0000-7000-8000-000000000002",
  repeatedDaemon: "019a1e11-0000-7000-8000-000000000003",
  repeatedBuilds: "019a1e11-0000-7000-8000-000000000004",
};

/** The undrawn machine's four-pane window, the one `tmuxPlace` names: each session reports its
 *  own copy of its layout, and the Planner's, the freshest, still names four panes, so the
 *  session in the pane `%7` the split made is in no pane the drawing names. */
function undrawnSessions(now: number): SeededSession[] {
  return [
    machineSession(MACHINES_IDS.undrawnPlanner, "Planner", {
      host: UNDRAWN_HOST,
      lastSeen: now,
      place: tmuxPlace({ pane_id: "%0", pane_index: 0 }),
    }),
    machineSession(MACHINES_IDS.undrawnBuilder, "Builder", {
      host: UNDRAWN_HOST,
      lastSeen: now - 20_000,
      place: tmuxPlace({ pane_id: "%1", pane_index: 1 }),
    }),
    machineSession(MACHINES_IDS.undrawnTester, "Tester", {
      host: UNDRAWN_HOST,
      lastSeen: now - 20_000,
      place: tmuxPlace({ pane_id: "%2", pane_index: 2 }),
    }),
    machineSession(MACHINES_IDS.undrawnReviewer, "Reviewer", {
      host: UNDRAWN_HOST,
      lastSeen: now - 20_000,
      place: tmuxPlace({ pane_id: "%3", pane_index: 3 }),
    }),
    machineSession(MACHINES_IDS.undrawnSplit, "Just split", {
      host: UNDRAWN_HOST,
      lastSeen: now - 1_000,
      place: tmuxPlace({ layout: FIVE_PANE_LAYOUT, pane_id: "%7", pane_index: 4 }),
    }),
  ];
}

/** One machine running the person's tmux server and a Legion daemon's, each holding a window
 *  `@0` and a window `@1` of one pane each. */
function repeatedSessions(now: number): SeededSession[] {
  const lastSeen = now - 30_000;
  return [
    machineSession(MACHINES_IDS.repeatedShell, "Shell", {
      host: REPEATED_HOST,
      lastSeen,
      place: tmuxPlace({
        layout: onePaneLayout(0),
        window_id: "@0",
        window_index: 0,
        window_name: "shell",
      }),
    }),
    machineSession(MACHINES_IDS.repeatedEditor, "Editor", {
      host: REPEATED_HOST,
      lastSeen,
      place: tmuxPlace({ layout: onePaneLayout(1), pane_id: "%1" }),
    }),
    machineSession(MACHINES_IDS.repeatedDaemon, "Legion daemon", {
      host: REPEATED_HOST,
      lastSeen,
      place: tmuxPlace({
        layout: onePaneLayout(9),
        pane_id: "%9",
        server_pid: "9001",
        session_name: "legion",
        socket: DAEMON_SOCKET,
        window_id: "@0",
        window_index: 0,
        window_name: "daemon",
      }),
    }),
    machineSession(MACHINES_IDS.repeatedBuilds, "Builds", {
      host: REPEATED_HOST,
      lastSeen,
      place: tmuxPlace({
        layout: onePaneLayout(8),
        pane_id: "%8",
        server_pid: "9001",
        session_name: "legion",
        socket: DAEMON_SOCKET,
        window_name: "builds",
      }),
    }),
  ];
}

/** The sessions of the `machines` state, heard from at `now`, in the order the seed lists them. */
function machinesSessions(now: number): SeededSession[] {
  const lastSeen = now - 30_000;
  return [
    machineSession(MACHINES_IDS.kubeOne, "Runner one", { host: CLUSTER_HOST, lastSeen }),
    machineSession(MACHINES_IDS.kubeTwo, "Runner two", { host: CLUSTER_HOST, lastSeen }),
    // On another machine, so the Agents page the link opens has something to leave out.
    machineSession(MACHINES_IDS.elsewhere, "Devbox planner", { host: "some-devbox", lastSeen }),
    machineSession(MACHINES_IDS.here, "Planner", {
      dir: "/workspaces/cybermonklabs/legion/infra-883",
      host: SHARED_NAME_HOST,
      lastSeen,
      place: lonePlace(3),
    }),
    machineSession(MACHINES_IDS.sharedReviewer, "Reviewer", {
      dir: "/workspaces/cybermonklabs/legion/infra-812",
      host: SHARED_NAME_HOST,
      lastSeen,
      place: lonePlace(4),
    }),
    ...widthMachineSessions(now),
    ...undrawnSessions(now),
    ...repeatedSessions(now),
  ];
}

/** The sessions of the `machines` state, as the inventory reads them. */
export const MACHINES_SESSIONS: readonly MachineSession[] = aged(machinesSessions);

/** The sessions of the `machines-one` state, as the inventory reads them: two tmux servers, a
 *  session on the Tester's pane from an older heartbeat, and one session in no pane. */
export const MACHINES_ONE_SESSIONS: readonly MachineSession[] = aged(drawnMachineSessions);

export interface MachinesScene {
  readonly clusterHost: string;
  readonly elsewhere: string;
  readonly kubeOne: string;
  readonly repeated: {
    readonly builds: string;
    readonly daemon: string;
    readonly editor: string;
    readonly shell: string;
  };
  readonly repeatedHost: string;
  readonly sharedNameHost: string;
  readonly undrawn: {
    readonly builder: string;
    readonly planner: string;
    readonly reviewer: string;
    readonly split: string;
    readonly tester: string;
  };
  readonly undrawnHost: string;
  readonly widthHost: string;
}

export const machinesState = defineState({
  id: "machines",
  fixed: MACHINES_IDS,
  scene: (ids): MachinesScene => ({
    clusterHost: CLUSTER_HOST,
    elsewhere: ids.elsewhere,
    kubeOne: ids.kubeOne,
    repeated: {
      builds: ids.repeatedBuilds,
      daemon: ids.repeatedDaemon,
      editor: ids.repeatedEditor,
      shell: ids.repeatedShell,
    },
    repeatedHost: REPEATED_HOST,
    sharedNameHost: SHARED_NAME_HOST,
    undrawn: {
      builder: ids.undrawnBuilder,
      planner: ids.undrawnPlanner,
      reviewer: ids.undrawnReviewer,
      split: ids.undrawnSplit,
      tester: ids.undrawnTester,
    },
    undrawnHost: UNDRAWN_HOST,
    widthHost: WIDTH_HOST,
  }),
  make: async ({ agents }) => {
    await agents.setLiveSessions(machinesSessions(Date.now()));
    return MACHINES_IDS;
  },
});

export interface MachinesOneScene {
  readonly drawHost: string;
}

export const machinesOneState = defineState({
  id: "machines-one",
  fixed: { drawHost: DRAW_HOST },
  scene: (ids): MachinesOneScene => ({ drawHost: ids.drawHost }),
  make: async ({ agents }) => {
    await agents.setLiveSessions(drawnMachineSessions(Date.now()));
    return { drawHost: DRAW_HOST };
  },
});
