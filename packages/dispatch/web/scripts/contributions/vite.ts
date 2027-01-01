// Renders the contribution index at the start of a build and of the dev server. While the dev server
// runs, it renders again whenever a contribution file, a file that a kind reads (its `reads`) or a
// file of this script is added, changed or removed. That render runs render.ts in a new process: a
// kind imports modules such as web/src/route-data.ts, and this process keeps the copy it loaded
// first. After a change to a file of this script, such as a kind added or removed, a new process
// also gives the triggers again (`render.ts --triggers`).
//
// Vite bundles the config and the files it imports into a temporary module, so render.ts is loaded
// at run time from its own path under the config's root: bundled, it would look for `kinds/` and the
// package beside the temporary module. The config runs under Bun (`bun --bun vite`), which runs
// render.ts as it is.

import { execFile } from "node:child_process";
import { join, resolve, sep } from "node:path";
import type { Plugin } from "vite";

type Render = typeof import("./render");
type WatchTriggers = import("./render").WatchTriggers;

interface Run {
  readonly failed: boolean;
  readonly stdout: string;
  readonly stderr: string;
}

function runScript(script: string, args: readonly string[]): Promise<Run> {
  const { promise, resolve: done } = Promise.withResolvers<Run>();
  execFile(process.execPath, [script, ...args], (error, stdout, stderr) => {
    done({ failed: error !== null, stderr: stderr.trim() || (error?.message ?? ""), stdout });
  });
  return promise;
}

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
      const ownFiles = `${scriptDir()}${sep}`;
      const isOwnFile = (path: string): boolean => resolve(path).startsWith(ownFiles);
      let watch: Promise<WatchTriggers> = loadRender().then(async ({ loadKinds, watchTriggers }) =>
        watchTriggers(await loadKinds())
      );
      const refreshTriggers = async (): Promise<void> => {
        const run = await runScript(script, ["--triggers"]);
        if (run.failed) {
          logger.error(run.stderr, { timestamp: true });
          return;
        }
        watch = Promise.resolve(JSON.parse(run.stdout) as WatchTriggers);
      };
      const renderOnce = async (scriptChanged: boolean): Promise<void> => {
        if (scriptChanged) await refreshTriggers();
        const run = await runScript(script, []);
        for (const line of run.stdout.split("\n")) {
          if (line !== "") logger.info(`contributions: ${line}`, { timestamp: true });
        }
        if (run.failed) logger.error(run.stderr, { timestamp: true });
      };
      // One render at a time, then one more for the changes made while it ran, so that an older
      // render cannot write after a newer one.
      let running = false;
      let again = false;
      let scriptChanged = false;
      const renderAgain = async (): Promise<void> => {
        if (running) {
          again = true;
          return;
        }
        running = true;
        do {
          again = false;
          const changed = scriptChanged;
          scriptChanged = false;
          await renderOnce(changed);
        } while (again);
        running = false;
      };
      const onChange = async (path: string): Promise<void> => {
        const { triggers } = await loadRender();
        if (isOwnFile(path)) {
          scriptChanged = true;
          await renderAgain();
        } else if (triggers(await watch, path)) {
          await renderAgain();
        }
      };
      for (const event of ["add", "change", "unlink"] as const) {
        server.watcher.on(event, (path: string) => void onChange(path));
      }
    },
  };
}
