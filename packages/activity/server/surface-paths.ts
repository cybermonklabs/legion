import { resolve } from "node:path";

/** The server surfaces: `server/surfaces/<name>/index.ts`. */
export const surfaceDirectory = resolve(import.meta.dir, "surfaces");
/** The pages: `web/src/surfaces/<name>/`, where a page may keep its `first-read.ts`. */
export const webSurfaceDirectory = resolve(import.meta.dir, "../web/src/surfaces");

/** The file named `file` in each folder directly under `directory`, by path. */
export function surfacePaths(directory: string, file = "index.ts"): string[] {
  const entries = new Bun.Glob(`*/${file}`);
  return Array.from(entries.scanSync({ cwd: directory, absolute: true }), String).sort();
}
