/** The reporter e2e/__tests__/shard-split.test.ts lists a whole selection of the real config
 *  through: it writes the units `preprocess` of e2e/shard-reporter.ts would place that selection's
 *  rows in, each its key and its rows (`placementUnits`), to the file UNITS_OUTPUT names, as one
 *  JSON array. The test places those units itself and holds each leg's listing to the placement,
 *  so the units it places are built by the same code `preprocess` builds them with. */
import { writeFileSync } from "node:fs";
import type { FullConfig, Reporter, Suite } from "@playwright/test/reporter";

import { placementUnits } from "../../shard-reporter";
import { dependencyProjects } from "../../shard-split";

export default class UnitsReporter implements Reporter {
  printsToStdio(): boolean {
    return false;
  }

  onBegin(_config: FullConfig, suite: Suite): void {
    const output = process.env.UNITS_OUTPUT;
    if (!output) throw new Error("units.reporter.ts needs UNITS_OUTPUT to name its file");
    const setups = dependencyProjects(
      suite.suites.map((projectSuite) => projectSuite.project() ?? {})
    );
    const units = placementUnits(suite, setups).map(({ key, rows }) => ({ key, rows }));
    writeFileSync(output, JSON.stringify(units));
  }
}
