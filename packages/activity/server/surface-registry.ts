import { openModel, type TimeRange } from "./model";
import type { StoreReader } from "./sources/store";
import type { Sources } from "./sources/types";
import type { SurfaceDependencies, SurfaceModule } from "./surface-modules";

export function registerSurfaces(surfaces: readonly SurfaceModule[], store: StoreReader) {
  if (surfaces.length === 0) throw new Error("The Activity build has no registered surfaces.");
  const migrations = surfaces.flatMap((surface) => surface.migrations ?? []);
  const steps = surfaces.flatMap((surface) => surface.refresh?.(store) ?? []);
  return {
    routes(deps: Omit<SurfaceDependencies, "store">) {
      return surfaces.flatMap((surface) => surface.routes({ ...deps, store }));
    },
    openWriter(path: string) {
      const model = openModel(path, migrations);
      return {
        ...model,
        refresh(sources: Sources, range: TimeRange, signal: AbortSignal) {
          return model.refresh(sources, range, signal, steps);
        },
      };
    },
  };
}
