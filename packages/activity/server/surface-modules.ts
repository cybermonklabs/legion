import type { Scope } from "../shared/contract";
import type { CurrentGrant } from "./access";
import type { Route } from "./http";
import type { Migration, ReadModel, RefreshStep } from "./model";
import type {
  IssueTimelineReplayProof,
  IssueTimelineReplayVisibility,
  ShownSessions,
} from "./model/issue-timeline";
import type { StoreReader } from "./sources/store";
import type { Sources } from "./sources/types";
import { surfaceDirectory, surfacePaths } from "./surface-paths";

/** The parent side of a surface child process: messages use structured clone serialization. */
export interface SurfaceChild {
  /** The process ID, or a rejection if the process could not start. */
  readonly started: Promise<number>;
  /** The exit code reported once the launcher has closed. */
  readonly exited: Promise<number>;
  /** A synchronous handoff refusal reported while the launcher still needs to exit. */
  readonly handoffFailure?: { cause: unknown };
  send(message: unknown): void;
  kill(signal?: NodeJS.Signals): void;
  /** Resident memory in bytes; undefined once the process is gone. */
  residentBytes(): number | undefined;
}
/** The child side: one channel to the process that started it. */
export interface SurfaceChannel {
  send(message: unknown): void;
  receive(handler: (message: unknown) => void): void;
}
export type SurfaceDependencies = {
  model: ReadModel;
  sources: Sources;
  store: StoreReader;
  dispatchOrigin?: string;
};
/** A main route gets no read model, sources or store: a read on the main event loop delays every
 * request. It reads in a surface child process instead. */
export type MainRouteDependencies = {
  dispatchOrigin?: string;
  currentGrant?: CurrentGrant;
  /** Checks committed visibility for the projects and events used by a saved Ask result. */
  issueTimelineVisibility(
    projects: readonly string[],
    saved?: IssueTimelineReplayProof
  ): IssueTimelineReplayVisibility;
  /** Whether a recorded hold withdraws a project of `scope`, as the handler checks a request. It
   * throws when the holds cannot be read. */
  scopeHeld?(scope: Scope): boolean;
  /** Whether an Ask answer that showed `shown` would now show a session whose title and
   * transcript a recorded hold withholds, or can no longer tell (`answerWithholds`). It throws
   * when the holds cannot be read. */
  answerWithholds?(shown: ShownSessions): boolean;
  /** Requests a surface process from the service's entry file. The service stops it on shutdown,
   * including launches still in progress. */
  spawnSurface(name: string, receive: (message: unknown) => void): SurfaceChild;
};
export type SurfaceProcess = {
  name: string;
  run(deps: SurfaceDependencies, channel: SurfaceChannel): Promise<void>;
};
export type SurfaceModule = {
  routes(deps: SurfaceDependencies): readonly Route[];
  /** Routes that keep state between requests, served by the service's main process. */
  mainRoutes?(deps: MainRouteDependencies): readonly Route[];
  migrations?: readonly Migration[];
  refresh?(store: StoreReader): readonly RefreshStep[];
  /** Work that must outlive one request or run longer than a read worker allows, such as a job. */
  surfaceProcess?: SurfaceProcess;
};

export async function loadSurfaceModules(
  directory: string = surfaceDirectory
): Promise<SurfaceModule[]> {
  return Promise.all(
    surfacePaths(directory).map(async (path): Promise<SurfaceModule> => {
      const module = await import(path);
      if (typeof module.routes !== "function")
        throw new Error(`Activity surface must export routes(): ${path}`);
      return module;
    })
  );
}
