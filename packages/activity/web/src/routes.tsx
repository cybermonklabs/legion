import type { SurfaceDescriptor } from "./surface";

const modules = import.meta.glob<SurfaceDescriptor>("./surfaces/*/index.tsx", {
  eager: true,
  import: "default",
});

export const surfaces = Object.values(modules).sort((a, b) => a.order - b.order);
const byPath = new Map(surfaces.map((surface) => [surface.path, surface]));
if (surfaces.length !== byPath.size) throw new Error("Activity surface paths must be unique.");

export function resolveSurface(path: string) {
  return path === "/"
    ? (byPath.get("/") ?? byPath.get("/timeline"))
    : byPath.get(path as SurfaceDescriptor["path"]);
}
