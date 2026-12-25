import { openModel, type TimeRange } from "./model";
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
  // Built at the first refresh, in the writer process: a surface may read its settings from the
  // writer's environment, which the service process need not have.
  let steps: ReturnType<NonNullable<SurfaceModule["refresh"]>>[number][] | undefined;
  const refreshSteps = () =>
    (steps ??= surfaces.flatMap((surface) => surface.refresh?.(store) ?? []));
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
    openWriter(path: string) {
      const model = openModel(path, migrations);
      return {
        ...model,
        refresh(
          sources: Sources,
          range: TimeRange,
          signal: AbortSignal,
          onOperation?: (operation: string) => void
        ) {
          return model.refresh(sources, range, signal, refreshSteps, { onOperation });
        },
      };
    },
  };
}
