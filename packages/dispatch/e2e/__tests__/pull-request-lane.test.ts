/** The budget the pull-request lane is held to, read from the config the lane runs.
 *
 *  `.github/workflows/dispatch-browser.yaml`'s shard job runs the pull-request lane as
 *  `--project=chromium --project=iphone --project=stub --project=stub-phone` with
 *  `--grep=(^|\s)@pr(\s|$)`. The full lane runs every shared project with no grep, except that
 *  c-quiet's file runs in its own Chromium leg of the alone job. Actual Playwright listings hold
 *  that partition to the former unfiltered selection, with each row present once, and hold the
 *  pull-request lane to two numbers, so a row added without a thought about which lane answers
 *  it fails here rather than on the day the lane is ten minutes slower than it was.
 *
 *  The budget is dispatch://INFRA-1407's R1: 350. It was 330 for a while, twenty rows held for
 *  dispatch://INFRA-1410 and dispatch://INFRA-1511, and both of those are done.
 *
 *  Why at most 150 outside the stubbed projects: a real-stack row pays a Go server, a Postgres,
 *  three fakes, a sign-in and a database reset, and R1 holds the lane to 150 of them. The rest
 *  of the lane is the stubbed layer, which pays none of that.
 *
 *  A row with no `@pr` tag is not lost: it runs on the full lane, which `ci.yaml` runs for every
 *  merge group and `.github/workflows/dispatch-browser-nightly.yaml` runs daily, so `main` is
 *  gated exactly as it was. What such a row loses is feedback on the pull request itself.
 */
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { laneArm, laneProjects, laneValue } from "../../web/src/__tests__/reference-lane";
import {
  type ListedRow,
  pullRequestLaneProjects,
  rowsOfListing,
  stubProjectNames,
  tagged,
} from "../configurations";
import { rowLimit } from "./bounded-subprocess";
import { listing, projectArguments, retained } from "./playwright-listing";

/** Start the three baseline listings together: the pull-request rows, the default selection for
 *  the stubbed rows, and the former full selection before its file is isolated. The routing
 *  check lists the shared and isolated selections after these finish. */
const lane = retained(
  listing(import.meta.url, "e2e/playwright.config.ts", {}, [
    ...projectArguments(pullRequestLaneProjects),
    "--grep",
    tagged("pr").source,
  ])
);
const defaultSelection = retained(listing(import.meta.url, "e2e/playwright.config.ts", {}));

// Hold both arms to the selections compared below, not a second list that can miss a script change.
const fullArm = laneArm("full");
const pullRequestArm = laneArm("pull-request");
const pullRequestProjects = laneProjects(pullRequestArm);
const pullRequestGrep = laneValue(pullRequestArm, "lane_grep");
const fullProjects = laneProjects(fullArm);
const fullSelection = retained(
  listing(import.meta.url, "e2e/playwright.config.ts", {}, projectArguments(fullProjects))
);

// Read the added isolated selection from the workflow, not a second copy of its file filter.
const workflow = Bun.YAML.parse(
  readFileSync(
    new URL("../../../../.github/workflows/dispatch-browser.yaml", import.meta.url),
    "utf8"
  )
) as {
  jobs: {
    alone: {
      strategy: {
        matrix: { project: string[]; include: { project: string; file: string }[] };
      };
    };
  };
};
const aloneMatrix = workflow.jobs.alone.strategy.matrix;

// Keep listings behind named promises, as the row-limit scan expects of this file.
// Wait for all baselines before starting the two routing listings.
const routedSelection = retained(
  Promise.all([lane, defaultSelection, fullSelection]).then(() => {
    const files = (laneValue(fullArm, "lane_files") ?? "").split(/\s+/u).filter(Boolean);
    return Promise.all([
      listing(import.meta.url, "e2e/playwright.config.ts", {}, [
        ...projectArguments(fullProjects),
        ...files,
      ]),
      ...aloneMatrix.include.map(({ project, file }) =>
        listing(import.meta.url, "e2e/playwright.config.ts", {}, [
          ...projectArguments([project]),
          file,
          "--workers=1",
          "--retries=0",
        ])
      ),
    ]);
  })
);

test(
  "the full lane preserves every row once, isolates c-quiet, and includes the pull-request lane",
  async () => {
    expect(fullProjects.length).toBeGreaterThan(0);
    expect(pullRequestProjects).toEqual([...pullRequestLaneProjects]);
    expect(pullRequestGrep).toBe(`--grep=${tagged("pr").source}`);
    expect(laneValue(pullRequestArm, "lane_files")).toBe("");
    expect(laneValue(fullArm, "lane_grep")).toBe("");
    expect(aloneMatrix.project).not.toContain("chromium");
    const key = (row: ListedRow) =>
      JSON.stringify([row.project, row.file, row.title, row.expectedStatus]);
    const [subsetListing, formerListing] = await Promise.all([lane, fullSelection]);
    const [shardListing, ...isolatedListings] = await routedSelection;
    const former = rowsOfListing(formerListing);
    const shards = rowsOfListing(shardListing);
    const isolated = isolatedListings.flatMap(rowsOfListing);
    const quiet = former.filter((row) => row.file === "issues-list-events.e2e.ts");
    expect(quiet.map((row) => row.project)).toEqual([
      "chromium",
      "chromium",
      "chromium",
      "chromium",
    ]);
    expect(quiet[0]?.title).toStartWith("c-quiet:");
    expect(quiet[0]?.expectedStatus).toBe("passed");
    expect(quiet.slice(1).map((row) => row.title)).toEqual([
      "c-quiet rank failure: after an event that changes one loaded page, the failed rank read is one request, its rows show Rank not read, and one press of Retry is one more request",
      "c-quiet rank drag: while a drag is held, a failed rank read and an inherited chain keep the drop at the place under the pointer",
      "c-quiet page failure: a failed page 0 ends a three-page wave until Retry, which reads each marked page once and restores fresh held pages",
    ]);
    expect(quiet.every((row) => row.expectedStatus === "passed")).toBe(true);
    expect(shards.filter((row) => row.file === "issues-list-events.e2e.ts")).toEqual([]);
    expect(isolated).toEqual(quiet);
    const combined = [...shards, ...isolated].map(key);
    // Compare sorted lists, not sets: a duplicated row must fail along with a missing row.
    expect(combined.sort()).toEqual(former.map(key).sort());
    const subset = rowsOfListing(subsetListing);
    const full = new Set(combined);
    expect(subset.length).toBeGreaterThan(0);
    expect(subset.filter((row) => !full.has(key(row))).map(key)).toEqual([]);
  },
  rowLimit("listing", "listing")
);

/** The number of rows the pull-request lane may schedule (dispatch://INFRA-1407's R1). */
const laneBudget = 350;
/** Of those, the number that may drive the real stack. */
const realStackBudget = 150;

test(
  "the pull-request lane stays inside its budget, and inside its real-stack share",
  async () => {
    const rows = rowsOfListing(await lane);
    const realStack = rows.filter((row) => !stubProjectNames.includes(row.project));
    expect(
      rows.length,
      `The pull-request lane schedules ${rows.length} rows, and its budget is ${laneBudget}, ` +
        "dispatch://INFRA-1407's R1. Take the `@pr` tag off the rows this lane " +
        "answers least, which leaves them running on the full lane at the merge queue and the " +
        "nightly."
    ).toBeLessThanOrEqual(laneBudget);
    expect(
      realStack.length,
      `${realStack.length} rows of the pull-request lane drive the real stack, and the budget ` +
        `is ${realStackBudget}: a real-stack row pays a Go server, a Postgres, three fakes, a ` +
        "sign-in and a database reset. Move the row to the stubbed layer " +
        '(packages/dispatch/e2e/stub/README.md, "The stubbed layer") or take its `@pr` tag off.'
    ).toBeLessThanOrEqual(realStackBudget);
  },
  rowLimit("listing")
);

test(
  "every stubbed row carries the tag, so none of them is left off the pull-request lane",
  async () => {
    // The stubbed layer exists to answer a pull request, so a stubbed row that the lane does not
    // schedule is a row whose cost was paid and whose feedback was given away.
    const stubbed = rowsOfListing(await defaultSelection).filter((row) =>
      stubProjectNames.includes(row.project)
    );
    const untagged = stubbed.filter((row) => !tagged("pr").test(row.title));
    expect(
      untagged.map((row) => `${row.file} › ${row.title}`),
      "A stubbed row with no `@pr` tag runs on the full lane alone, which is the one lane it was " +
        "never written for. Append ` @pr` to its title."
    ).toEqual([]);
    expect(stubbed.length).toBeGreaterThan(0);
  },
  rowLimit("listing")
);
