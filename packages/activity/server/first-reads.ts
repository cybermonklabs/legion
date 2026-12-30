import type { FirstRead } from "../web/src/surface";
import { checkFirstRead } from "./http";
import { surfacePaths, webSurfaceDirectory } from "./surface-paths";

/**
 * The pages' first reads: the `firstRead` export of each `web/src/surfaces/<name>/first-read.ts`,
 * so a page adds its file and edits no list. The build replaces this module with a loader that
 * names the same files in `import()` calls (`surfaceIndexPlugin` in build.ts), so the bundle holds
 * them and the compiled server, which has no source tree, imports them when the loader runs.
 */
export async function loadFirstReads(directory = webSurfaceDirectory): Promise<FirstRead[]> {
  return Promise.all(
    surfacePaths(directory, "first-read.ts").map(async (path) => {
      // A source run loads the pages' files it finds on disk, so no static import can name them.
      const module: unknown = await import(path);
      return checkFirstRead(module, path);
    })
  );
}
