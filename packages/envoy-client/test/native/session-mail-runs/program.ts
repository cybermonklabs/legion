import type { ClientStart, RunRights, SessionRunClient } from "./client";
import type { Reached } from "./data";
import type { HostRecord } from "./host";
import type { Finding } from "./judging";
import { MODES, SESSION } from "./messages";

export interface Outcome {
  readonly findings: readonly Finding[];
  readonly reached: Reached;
  /** The heartbeats, by their number in the run, at which a fault shows what it shows at the one before. */
  readonly quietHeartbeats: ReadonlySet<number>;
  readonly log: readonly string[];
}

export interface PlayOptions {
  readonly keepsLog?: boolean;
}

interface Connection {
  readonly number: number;
  readonly rights: RunRights;
  isBroken: boolean;
  isListening: boolean;
}

export interface Running {
  isGone: boolean;
  isClosing: boolean;
  connection: Connection | undefined;
  readonly notNows: Map<string, number>;
}

export interface Program extends Running {
  readonly client: SessionRunClient;
}

/** What the host hands to a program that starts, all of it from its disk. */
export function startFrom(host: HostRecord, rights: RunRights, program: number): ClientStart {
  return {
    session: SESSION,
    presence: presenceOf(program),
    rights,
    changes: [...host.changes],
    ...(host.savedList === undefined ? {} : { savedList: host.savedList }),
    listWasAsked: host.listWasAsked,
    isNew: host.isNew,
    ...(host.projectRecord === undefined ? {} : { projectRecord: host.projectRecord }),
    ...(host.pathChangeSaved === undefined ? {} : { pathChangeSaved: host.pathChangeSaved }),
    listConfirmedAt: host.listConfirmedAt,
  };
}

function presenceOf(program: number) {
  return {
    protocol: 1 as const,
    session_id: SESSION,
    client_instance_id: `program-${program}`,
    instance_missing: false,
    plugin: "runs",
    plugin_version: "1.0.0",
    machine_id: "machine",
    host: "host",
    dir: "/runs",
    title: "",
    capabilities: MODES,
  };
}
