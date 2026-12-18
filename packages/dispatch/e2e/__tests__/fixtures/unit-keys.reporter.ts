/** The reporter e2e/__tests__/shard-split.test.ts lists each whole selection of the real config
 *  through: it writes the units `preprocess` of e2e/shard-reporter.ts places that selection's rows
 *  in - each unit's key and its rows as `rowOf` builds them - to the file UNIT_KEYS_OUTPUT names,
 *  as one JSON array. They are built by `unitsOf`, the code `preprocess` places by, so the test
 *  places the listing by the units a leg is placed by: a `describe` the reporter keeps whole (one
 *  that calls `seedOncePerBlock`, e2e/block-seed.ts) is one unit there too. */
import { writeFileSync } from "node:fs";
import type { FullConfig, Reporter, Suite } from "@playwright/test/reporter";

import { unitsOf } from "../../shard-reporter";
import { dependencyProjects } from "../../shard-split";

export default class UnitKeysReporter implements Reporter {
  printsToStdio(): boolean {
    return false;
  }

  onBegin(_config: FullConfig, suite: Suite): void {
    const output = process.env.UNIT_KEYS_OUTPUT;
    if (!output) throw new Error("unit-keys.reporter.ts needs UNIT_KEYS_OUTPUT to name its file");
    const setups = dependencyProjects(
      suite.suites.map((projectSuite) => projectSuite.project() ?? {})
    );
    const units = unitsOf(suite, setups).map(({ key, rows }) => ({ key, rows }));
    writeFileSync(output, JSON.stringify(units));
  }
}
