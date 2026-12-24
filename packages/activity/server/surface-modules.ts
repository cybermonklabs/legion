import type { Route } from "./http";
import type { Migration, ReadModel, RefreshStep } from "./model";
import type { StoreReader } from "./sources/store";
import type { Sources } from "./sources/types";
import { surfaceDirectory, surfacePaths } from "./surface-paths";

/** The parent side of a surface child process: messages use structured clone serialization. */
export interface SurfaceChild {
  readonly pid: number;
  readonly exited: Promise<number>;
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
  /** Present only in the main process. Starts the named surface child process from the service's
   * entry file, with its own read model, sources and store. */
  spawnSurface?: (name: string, receive: (message: unknown) => void) => SurfaceChild;
};
export type SurfaceProcess = {
  name: string;
  run(deps: SurfaceDependencies, channel: SurfaceChannel): Promise<void>;
};
/** A main route gets no read model, sources or store: a read on the main event loop delays every
 * request. It reads in a surface child process instead. */
export type MainRouteDependencies = {
  dispatchOrigin?: string;
  /** Starts the named surface process from the service's entry file. The service kills the child
   * when it stops. */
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
      // The source runner loads new surfaces from disk. The build replaces this module with static imports.
      const module = await import(path);
      if (typeof module.routes !== "function")
        throw new Error(`Activity surface must export routes(): ${path}`);
      return module;
    })
  );
}
