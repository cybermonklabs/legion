// Renders the contribution index at the start of a build and of the dev server, and again while the
// dev server runs, whenever a contribution file is added, changed or removed.

import type { Plugin } from "vite";
import { isContributionFile, loadKinds, renderContributions } from "./render";

export function contributionsIndex(): Plugin {
  return {
    name: "dispatch-contributions",
    async buildStart() {
      await renderContributions();
    },
    configureServer(server) {
      const kinds = loadKinds();
      const renderAgain = async (path: string) => {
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
