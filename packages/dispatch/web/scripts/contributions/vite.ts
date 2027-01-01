// Renders the contribution index at the start of a build and of the dev server. While the dev server
// runs, it renders again whenever a contribution file, a file that a kind reads (its `reads`) or a
// file of this script is added, changed or removed. That render runs render.ts in a new process: a
// kind imports modules such as web/src/route-data.ts, and this process keeps the copy it loaded
// first. The triggers themselves are the kinds' as the dev server started.
//
// Vite bundles the config and the files it imports into a temporary module, so render.ts is loaded
// at run time from its own path under the config's root: bundled, it would look for `kinds/` and the
// package beside the temporary module. The config runs under Bun (`bun --bun vite`), which runs
// render.ts as it is.

import { execFile } from "node:child_process";
import { join, resolve, sep } from "node:path";
import type { Plugin } from "vite";

type Render = typeof import("./render");

export function contributionsIndex(): Plugin {
  let render: Promise<Render> | undefined;
  let root: string | undefined;
  const scriptDir = (): string => {
    if (root === undefined) throw new Error("dispatch-contributions: the config is not resolved");
    return join(root, "scripts", "contributions");
  };
  const loadRender = (): Promise<Render> => {
    render ??= import(join(scriptDir(), "render.ts")) as Promise<Render>;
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
      const logger = server.config.logger;
      const script = join(scriptDir(), "render.ts");
      const triggers = loadRender().then(async ({ isContributionFile, loadKinds, PACKAGE_DIR }) => {
        const kinds = await loadKinds();
        const reads = new Set(
          kinds.flatMap((kind) => kind.reads ?? []).map((file) => resolve(PACKAGE_DIR, file))
        );
        const ownFiles = `${scriptDir()}${sep}`;
        return (path: string): boolean =>
          isContributionFile(kinds, path) ||
          reads.has(resolve(path)) ||
          resolve(path).startsWith(ownFiles);
      });
      const renderOnce = (): Promise<void> => {
        const { promise, resolve: done } = Promise.withResolvers<void>();
        execFile(process.execPath, [script], (error, stdout, stderr) => {
          for (const line of stdout.split("\n")) {
            if (line !== "") logger.info(`contributions: ${line}`, { timestamp: true });
          }
          if (error !== null) logger.error(stderr.trim() || error.message, { timestamp: true });
          done();
        });
        return promise;
      };
      // One render at a time, then one more for the changes made while it ran, so that an older
      // render cannot write after a newer one.
      let running = false;
      let again = false;
      const renderAgain = async (): Promise<void> => {
        if (running) {
          again = true;
          return;
        }
        running = true;
        do {
          again = false;
          await renderOnce();
        } while (again);
        running = false;
      };
      const onChange = async (path: string): Promise<void> => {
        if ((await triggers)(path)) await renderAgain();
      };
      for (const event of ["add", "change", "unlink"] as const) {
        server.watcher.on(event, (path: string) => void onChange(path));
      }
    },
  };
}
