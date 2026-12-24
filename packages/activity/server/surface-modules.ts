import type { Route } from "./http";
import type { Migration, ReadModel, RefreshStep } from "./model";
import type { StoreReader } from "./sources/store";
import type { Sources } from "./sources/types";
import { surfaceDirectory, surfacePaths } from "./surface-paths";

export type SurfaceDependencies = {
  model: ReadModel;
  sources: Sources;
  store: StoreReader;
  dispatchOrigin?: string;
};
export type SurfaceModule = {
  routes(deps: SurfaceDependencies): readonly Route[];
  migrations?: readonly Migration[];
  refresh?(store: StoreReader): readonly RefreshStep[];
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
