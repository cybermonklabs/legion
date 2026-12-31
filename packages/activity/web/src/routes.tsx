import type { SurfaceDescriptor } from "./surface";

// The issue history page is served only by the history server. Its build puts history-routes.tsx
// in place of this module (vite.config.ts), so the main build does not import the page at all.
const modules = import.meta.glob<SurfaceDescriptor>(
  ["./surfaces/*/index.tsx", "!./surfaces/history/index.tsx"],
  { eager: true, import: "default" }
);

export const surfaces = Object.values(modules).sort((a, b) => a.order - b.order);
const byPath = new Map(surfaces.map((surface) => [surface.path, surface]));
if (surfaces.length !== byPath.size) throw new Error("Activity surface paths must be unique.");

export function resolveSurface(path: string) {
  return path === "/"
    ? (byPath.get("/") ?? byPath.get("/timeline"))
    : byPath.get(path as SurfaceDescriptor["path"]);
}
