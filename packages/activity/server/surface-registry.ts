import { openModel, type TimeRange } from "./model";
import { fillSurfaceHistory } from "./model/surface-history";
import type { StoreReader } from "./sources/store";
import type { Sources } from "./sources/types";
import type {
  MainRouteDependencies,
  SurfaceDependencies,
  SurfaceModule,
  SurfaceProcess,
} from "./surface-modules";

export function registerSurfaces(surfaces: readonly SurfaceModule[], store: StoreReader) {
  if (surfaces.length === 0) throw new Error("The Activity build has no registered surfaces.");
  const migrations = surfaces.flatMap((surface) => surface.migrations ?? []);
  let steps: ReturnType<NonNullable<SurfaceModule["refresh"]>> | undefined;
  function refreshSteps() {
    if (steps) return steps;
    const configured = surfaces.flatMap((surface) => surface.refresh?.(store) ?? []);
    const history = new Set<string>();
    for (const { surface, prepareHistory } of configured) {
      if (!prepareHistory) continue;
      if (history.has(surface))
        throw new Error(`Duplicate Activity history callback for ${surface}.`);
      history.add(surface);
    }
    steps = configured;
    return steps;
  }
  const processes = new Map<string, SurfaceProcess>();
  for (const { surfaceProcess } of surfaces) {
    if (!surfaceProcess) continue;
    if (processes.has(surfaceProcess.name))
      throw new Error(`Duplicate Activity surface process: ${surfaceProcess.name}`);
    processes.set(surfaceProcess.name, surfaceProcess);
  }
  return {
    routes(deps: Omit<SurfaceDependencies, "store">) {
      return surfaces.flatMap((surface) => surface.routes({ ...deps, store }));
    },
    mainRoutes(deps: MainRouteDependencies) {
      return surfaces.flatMap((surface) => surface.mainRoutes?.(deps) ?? []);
    },
    surfaceProcess(name: string) {
      const found = processes.get(name);
      if (!found) throw new Error(`No Activity surface process is named ${name}.`);
      return found;
    },
    /** The surface processes that the service keeps running (`SurfaceProcess.background`). */
    backgroundProcesses() {
      return [...processes.values()].filter(({ background }) => background === true);
    },
    openWriter(path: string, revision?: string) {
      const model = openModel(path, migrations);
      return {
        ...model,
        refresh(
          sources: Sources,
          range: TimeRange,
          signal: AbortSignal,
          onOperation?: (operation: string) => void
        ) {
          return model.refresh(sources, range, signal, refreshSteps, { onOperation, revision });
        },
        fillHistory(budgetEndsAt: number, signal: AbortSignal) {
          return fillSurfaceHistory(model, path, refreshSteps, budgetEndsAt, signal);
        },
      };
    },
  };
}
