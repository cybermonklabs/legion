import { type SurfaceDescriptor, shownSurfaces } from "./surface";

const modules = import.meta.glob<SurfaceDescriptor>("./surfaces/*/index.tsx", {
  eager: true,
  import: "default",
});

export const surfaces = shownSurfaces(
  Object.values(modules).sort((a, b) => a.order - b.order),
  import.meta.env.VITE_ACTIVITY_HISTORY === "1"
);
const byPath = new Map(surfaces.map((surface) => [surface.path, surface]));
if (surfaces.length !== byPath.size) throw new Error("Activity surface paths must be unique.");

export function resolveSurface(path: string) {
  return path === "/"
    ? (byPath.get("/") ?? byPath.get("/timeline") ?? surfaces[0])
    : byPath.get(path as SurfaceDescriptor["path"]);
}
