import type { FirstRead } from "../web/src/surface";
import { surfacePaths, webSurfaceDirectory } from "./surface-paths";

/**
 * The pages' first reads: the `firstRead` export of each `web/src/surfaces/<name>/first-read.ts`,
 * so a page adds its file and edits no list. The build replaces this module with static imports of
 * the same files (`surfaceIndexPlugin` in build.ts): the compiled server has no source tree.
 */
export async function loadFirstReads(directory = webSurfaceDirectory): Promise<FirstRead[]> {
  return Promise.all(
    surfacePaths(directory, "first-read.ts").map(async (path) => {
      // A source run loads the pages' files it finds on disk, so no static import can name them.
      const module: { firstRead?: FirstRead } = await import(path);
      if (typeof module.firstRead?.read !== "function")
        throw new Error(`A page's first-read.ts must export firstRead: ${path}`);
      return module.firstRead;
    })
  );
}
