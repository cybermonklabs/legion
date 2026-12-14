import type { FullConfig, Reporter, Suite } from "@playwright/test/reporter";

import { type LegLists, writeLegList } from "./shard-reporter";
import { dependencyProjects } from "./shard-split";

/** Writes the two row lists of a leg that Playwright's own `--shard` split places, in the shape
 *  e2e/shard-reporter.ts writes a shard leg's, so the merge job's reading one can hold the legs of
 *  one selection against each other (e2e/tools/leg-rows.ts). The alone job's `chromium-alone` legs
 *  name it (.github/scripts/dispatch-browser-alone-suite.sh): they take Playwright's split by row
 *  count rather than shard-reporter.ts's placement by row time
 *  (.github/ci-notes/dispatch-browser.md#alone-budget), and without their lists nothing would show
 *  a row of the project that neither leg ran, or that both ran.
 *
 *  It writes only in a run with `--shard`, where DISPATCH_E2E_LEG_ROWS_DIR names the directory and
 *  DISPATCH_E2E_LEG_ROWS_LEG the leg as the merge job names it (`alone-chromium-alone-shard-1`):
 *  `<leg>.selection.jsonl` in `preprocess`, which Playwright hands the whole selection before its
 *  own shard filter (types/testReporter.d.ts:238-241), and `<leg>.ran.jsonl` in `onBegin`, which
 *  it hands the rows that filter left this leg. It moves no row: it calls neither `skipSharding`
 *  nor `exclude`. */
export default class LegRowsReporter implements Reporter {
  /** Where this leg writes its lists; unset where the run is not sharded or names no directory
   *  or leg. */
  private lists?: LegLists;

  printsToStdio(): boolean {
    return false;
  }

  async preprocess({ config, suite }: { config: FullConfig; suite: Suite }): Promise<void> {
    const dir = process.env.DISPATCH_E2E_LEG_ROWS_DIR;
    const leg = process.env.DISPATCH_E2E_LEG_ROWS_LEG;
    if (!config.shard || !dir || !leg) return;
    const setups = dependencyProjects(
      suite.suites.map((projectSuite) => projectSuite.project() ?? {})
    );
    this.lists = { dir, leg, setups };
    writeLegList(this.lists, "selection", suite);
  }

  onBegin(_config: FullConfig, suite: Suite): void {
    if (this.lists) writeLegList(this.lists, "ran", suite);
  }
}
