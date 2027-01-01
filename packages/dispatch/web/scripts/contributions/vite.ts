// Renders the contribution index at the start of a build and of the dev server, and again while the
// dev server runs, whenever a contribution file is added, changed or removed.
//
// Vite bundles the config and the files it imports into a temporary module, so render.ts is loaded
// at run time from its own path under the config's root: bundled, it would look for `kinds/` and the
// package beside the temporary module.

import { join } from "node:path";
import type { Plugin } from "vite";

type Render = typeof import("./render");

export function contributionsIndex(): Plugin {
  let render: Promise<Render> | undefined;
  let root: string | undefined;
  const loadRender = (): Promise<Render> => {
    if (root === undefined) throw new Error("dispatch-contributions: the config is not resolved");
    render ??= import(join(root, "scripts", "contributions", "render.ts")) as Promise<Render>;
    return render;
  };
  return {
    name: "dispatch-contributions",
    configResolved(config) {
      root = config.root;
    },
    async buildStart() {
      await (await loadRender()).renderContributions();
    },
    configureServer(server) {
      const kinds = loadRender().then(({ loadKinds }) => loadKinds());
      const renderAgain = async (path: string) => {
        const { isContributionFile, renderContributions } = await loadRender();
        if (!isContributionFile(await kinds, path)) return;
        try {
          for (const module of await renderContributions()) {
            server.config.logger.info(`contributions: wrote ${module}`, { timestamp: true });
          }
        } catch (error) {
          server.config.logger.error(error instanceof Error ? error.message : String(error));
        }
      };
      for (const event of ["add", "change", "unlink"] as const) {
        server.watcher.on(event, (path: string) => void renderAgain(path));
      }
    },
  };
}
