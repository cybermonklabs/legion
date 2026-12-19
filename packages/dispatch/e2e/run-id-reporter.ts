import { randomUUID } from "node:crypto";
import { rmSync } from "node:fs";
import { join } from "node:path";
import type { FullConfig, Reporter } from "@playwright/test/reporter";

/** Where the update-refused group of test run `run` keeps what it stores under `outputDir`, a
 *  project's output directory (e2e/update-refused.multiprocess.e2e.ts). */
export function updateRefusedRunDirectory(outputDir: string, run: string): string {
  return join(outputDir, "update-refused-group", run);
}

/** Names each test run in `DISPATCH_E2E_RUN_ID`, in the process that starts its workers, and when
 *  the run ends removes the name and what the update-refused group stored under it
 *  (`updateRefusedRunDirectory`). That group keys its stored outcomes to the name, so a worker
 *  that replaces one later in the run replays them and a worker of a later run does not. It
 *  prints nothing.
 *
 *  A name `globalSetup` gave would last across runs: Playwright's UI and watch modes run it once
 *  for the whole session and every run of the session after it with no setup
 *  (node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/runner/index.js:7880 and
 *  `_innerRunTests`, :7045-7100), and keep the output directory between them (:7079). The
 *  config's reporters are made for every run, by the command line (:7172) and by those modes
 *  (:7082), in the process that forks the run's workers; `onBegin` runs before the run's first
 *  worker starts (`createRunTestsTasks`, :6557-6563) and each worker inherits that process's
 *  environment (:1918-1925). `onEnd` runs after every run, an interrupted one included (:6541).
 *  A run that never reaches it, a killed one, leaves a directory under a name no later run is
 *  given.
 *
 *  A `--reporter` on the command line, or a client that turns the config's reporters off,
 *  replaces this one. Such a run gets no name from it, and the group refuses to run without
 *  one. */
export default class RunIdReporter implements Reporter {
  #outputDirs: readonly string[] = [];

  onBegin(config: FullConfig): void {
    this.#outputDirs = [...new Set(config.projects.map((project) => project.outputDir))];
    process.env.DISPATCH_E2E_RUN_ID = randomUUID();
  }

  onEnd(): void {
    const run = process.env.DISPATCH_E2E_RUN_ID;
    delete process.env.DISPATCH_E2E_RUN_ID;
    if (run === undefined) return;
    for (const outputDir of this.#outputDirs) {
      rmSync(updateRefusedRunDirectory(outputDir, run), { force: true, recursive: true });
    }
  }
}
