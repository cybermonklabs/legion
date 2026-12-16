/** What the group targets' shards hold and leave out: the setup projects `e2e/shard-reporter.ts`
 *  leaves out of a shard's row lists (`dependencyProjects`, e2e/shard-split.ts), and the bus
 *  project, which no group target runs.
 *
 *  The two selections the group targets run are listed side by side, once each: a listing of the
 *  full config is a `node` of about 300 to 500 MiB, and a Legion pod's memory guard kills a file
 *  that starts many at once.
 */
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import {
  busProjectNames,
  busSpecPattern,
  type ListedRow,
  pullRequestLaneProjects,
  rowsOfListing,
  tagged,
} from "../configurations";
import { dependencyProjects } from "../shard-split";
import { rowLimit } from "./bounded-subprocess";
import { listing, projectArguments, retained } from "./playwright-listing";

test("a project another names as a dependency or teardown is a setup project, and no other", () => {
  expect(
    dependencyProjects([
      { dependencies: ["setup"], teardown: "cleanup" },
      { dependencies: [] },
      {},
      { dependencies: ["setup", "seed"] },
    ])
  ).toEqual(new Set(["setup", "cleanup", "seed"]));
  expect(dependencyProjects([{}, { dependencies: [] }])).toEqual(new Set());
});

const rowKey = (row: Pick<ListedRow, "project" | "file" | "title">) =>
  `${row.project} › ${row.file} › ${row.title}`;

/** Both selections start here, before any test, and run side by side. */
const selections = {
  "the default selection": retained(listing(import.meta.url, "e2e/playwright.config.ts", {})),
  "the pull-request lane": retained(
    listing(import.meta.url, "e2e/playwright.config.ts", {}, [
      ...projectArguments(pullRequestLaneProjects),
      "--grep",
      tagged("pr").source,
    ])
  ),
};

/** The group targets' runner, which this file holds to naming no bus project. */
const shardSuiteScript = readFileSync(
  new URL("../../../../.github/scripts/dispatch-browser-shard-suite.sh", import.meta.url),
  "utf8"
);

// The bus project's rows read the frames their stack's bus carried, and a group target's stacks
// have no bus: a run that selected the bus project beside the lane's other projects would be
// refused before it started (`busRunOf`, e2e/configurations.ts). So it is out of the default
// selection, every default project that would see a bus file ignores it (`busSpecPattern`), and it
// runs in a target of its own, `e2e_chromium_bus`; neither selection holds a row of it or of its
// files, and no lane of the group runner names it.
test(
  "no group target holds a row of the bus project or of a bus file",
  async () => {
    for (const project of busProjectNames) {
      expect(
        shardSuiteScript.includes(`--project=${project}`),
        `.github/scripts/dispatch-browser-shard-suite.sh names --project=${project}`
      ).toBe(false);
    }
    for (const [name, listed] of Object.entries(selections)) {
      const rows = rowsOfListing(await listed);
      expect(rows.length).toBeGreaterThan(0);
      expect(
        rows
          .filter((row) => busProjectNames.includes(row.project) || busSpecPattern.test(row.file))
          .map(rowKey),
        `the rows of ${name} that are the bus project's or in a bus file`
      ).toEqual([]);
    }
  },
  // Both selections, started together above.
  rowLimit("listing")
);
