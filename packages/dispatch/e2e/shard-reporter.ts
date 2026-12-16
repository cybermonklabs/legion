import { writeFileSync } from "node:fs";
import { join } from "node:path";
import type { FullConfig, Reporter, Suite } from "@playwright/test/reporter";

import { rowId } from "./leg-rows";
import { dependencyProjects } from "./shard-split";

/** Writes the two row lists of a sharded run's shard, which ci-ok's browser row reader holds
 *  against the other shards' (e2e/tools/dispatch-browser-target-rows.ts): a row of the selection
 *  that no shard ran, or that two ran, fails it by name. A run with no `--shard` writes nothing;
 *  each browser spec group's target runs as `--shard=1/1`, and each part of a split spec as
 *  `--shard=<k>/<m>` (.github/scripts/dispatch-browser-shard-suite.sh). Playwright's own `--shard`
 *  places the rows.
 *
 *  Where DISPATCH_E2E_LEG_ROWS_DIR names a directory - the group target's, which it keeps beside
 *  its blob report - it writes two lists there, one row a line (`rowId`, e2e/leg-rows.ts):
 *  `<leg>.selection.jsonl`, every row of the selection as `preprocess` reads it, which Playwright
 *  calls once, before any row and before its own shard filter, with the whole selection the
 *  command line made - its projects, its `--grep` and its positional filters, but not `--shard`
 *  (types/testReporter.d.ts:230-242); and `<leg>.ran.jsonl`, the rows `onBegin` is handed, which
 *  is what Playwright schedules on this shard after every filter. `<leg>` is DISPATCH_E2E_LEG_NAME
 *  where it is set (`<lane>-shard-<n>`), else `shard-N`. The second list is read from Playwright
 *  and not from this reporter's own reading, so a fault in one cannot hide in both.
 *
 *  A project another project names in `dependencies` or `teardown` is left out of both lists:
 *  Playwright runs it in full on every shard (`dependencyProjects`, in e2e/shard-split.ts). No
 *  project of this config has either today.
 *
 *  It is named in `e2e/playwright.config.ts`'s reporter list, and on the group target's command
 *  line (.github/scripts/dispatch-browser-shard-suite.sh), because a `--reporter` there replaces
 *  the config's list. */
export default class ShardReporter implements Reporter {
  /** Where this shard writes its lists, and which leg and setup projects they are of; unset where
   *  the run is not sharded or names no directory. */
  private lists?: { readonly dir: string; readonly leg: string; readonly setups: Set<string> };

  printsToStdio(): boolean {
    return false;
  }

  async preprocess({ config, suite }: { config: FullConfig; suite: Suite }): Promise<void> {
    const shard = config.shard;
    if (!shard) return;
    const dir = process.env.DISPATCH_E2E_LEG_ROWS_DIR;
    if (!dir) return;
    this.lists = {
      dir,
      leg: process.env.DISPATCH_E2E_LEG_NAME || `shard-${shard.current}`,
      setups: dependencyProjects(suite.suites.map((projectSuite) => projectSuite.project() ?? {})),
    };
    this.writeList("selection", suite);
  }

  onBegin(_config: FullConfig, suite: Suite): void {
    if (this.lists) this.writeList("ran", suite);
  }

  /** Writes `<dir>/<leg>.<kind>.jsonl`: every row of `suite` outside the setup projects,
   *  sorted, one a line. */
  private writeList(kind: "selection" | "ran", suite: Suite): void {
    if (!this.lists) return;
    const { dir, leg, setups } = this.lists;
    const rows = suite.suites
      // A project suite's name is its project's, else its title, which Playwright 1.64.1 makes the
      // project's name (`buildProjectSuite`, playwright/lib/runner/index.js:2671-2672).
      .filter((projectSuite) => !setups.has(projectSuite.project()?.name ?? projectSuite.title))
      .flatMap((projectSuite) => projectSuite.allTests().map((test) => rowId(test.titlePath())))
      .sort();
    writeFileSync(join(dir, `${leg}.${kind}.jsonl`), rows.length > 0 ? `${rows.join("\n")}\n` : "");
  }
}
