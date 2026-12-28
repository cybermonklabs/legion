import type { SurfaceDescriptor } from "./surface";

/** Surface descriptors in navigation order and their lookup by address. */
export interface SurfaceRegistry {
  surfaces: readonly SurfaceDescriptor[];
  resolveSurface(path: string): SurfaceDescriptor | undefined;
}

/** Builds the registry from the descriptors discovered by the current entry point. */
export function createSurfaceRegistry(descriptors: readonly SurfaceDescriptor[]): SurfaceRegistry {
  const surfaces = [...descriptors].sort((a, b) => a.order - b.order);
  const byPath = new Map<string, SurfaceDescriptor>(
    surfaces.map((surface) => [surface.path, surface])
  );
  if (surfaces.length !== byPath.size) throw new Error("Activity surface paths must be unique.");

  return {
    surfaces,
    resolveSurface(path) {
      return path === "/" ? (byPath.get("/") ?? byPath.get("/timeline")) : byPath.get(path);
    },
  };
}

let registry: SurfaceRegistry | undefined;

/** Discovers the browser's surface modules through Vite. */
export function browserSurfaceRegistry(): SurfaceRegistry {
  if (!registry) {
    const modules = import.meta.glob<SurfaceDescriptor>("./surfaces/*/index.tsx", {
      eager: true,
      import: "default",
    });
    registry = createSurfaceRegistry(Object.values(modules));
  }
  return registry;
}
