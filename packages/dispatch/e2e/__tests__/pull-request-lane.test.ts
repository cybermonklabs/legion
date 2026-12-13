/** The budget the pull-request lane is held to, read from the config the lane runs.
 *
 *  `.github/workflows/dispatch-browser.yaml`'s shard job runs the pull-request lane as
 *  `--project=chromium --project=iphone --project=stub --project=stub-phone
 *  --project=stub-layout` with `--grep=(^|\s)@pr(\s|$)`, and the full lane as every project with
 *  no grep. This lists the config exactly that way - the grep is `tagged("pr")`'s own source, so
 *  the two readings of the lane cannot select different rows - and holds the lane to two
 *  numbers, so a row added without a thought about which lane answers it fails here rather than
 *  on the day the lane is ten minutes slower than it was.
 *
 *  The budget is dispatch://INFRA-1407's R1: 350. It was 330 for a while, twenty rows held for
 *  dispatch://INFRA-1410 and dispatch://INFRA-1511, and both of those are done.
 *
 *  Why at most 150 outside the stubbed projects: a real-stack row pays a Go server, a Postgres,
 *  three fakes, a sign-in and a database reset, and R1 holds the lane to 150 of them. The rest
 *  of the lane is the stubbed layer, which pays none of that.
 *
 *  Except for the manual-only view-switch timing rows, a row with no `@pr` tag runs on the full
 *  lane, which `ci.yaml` runs for every merge group and
 *  `.github/workflows/dispatch-browser-nightly.yaml` runs daily, so `main` is gated exactly as it
 *  was. What such a full-lane row loses is feedback on the pull request itself.
 */
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { laneArm, laneProjects, laneValue } from "../../web/src/__tests__/reference-lane";
import {
  type ListedRow,
  nestingLayoutSpecs,
  pullRequestLaneProjects,
  rowsOfListing,
  stubProjectNames,
  tagged,
} from "../configurations";
import { rowLimit } from "./bounded-subprocess";
import { listing, projectArguments, retained } from "./playwright-listing";

/** Four listings read one config: the pull-request rows, the default selection for the stubbed
 *  rows, the full lane's actual projects, and the native ask-card command's selection.
 *  Start them here so collection runs concurrently. The full listing must cover both selections
 *  that the full lane replaces on a pull-request head. */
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
const manifest = JSON.parse(
  readFileSync(new URL("../../package.json", import.meta.url), "utf8")
) as { scripts: Record<string, string> };
const askCardCommand = manifest.scripts["e2e:ask-card:run"].split(/\s+/u);
const askCardSelection = retained(
  listing(import.meta.url, "e2e/playwright.config.ts", {}, askCardCommand.slice(4))
);
const rowKey = (row: Pick<ListedRow, "project" | "file" | "title">) =>
  JSON.stringify([row.project, row.file, row.title]);

test(
  "the full lane includes every row of the pull-request lane it replaces",
  async () => {
    expect(fullProjects.length).toBeGreaterThan(0);
    expect(pullRequestProjects).toEqual([...pullRequestLaneProjects]);
    expect(pullRequestGrep).toBe(`--grep=${tagged("pr").source}`);
    expect(laneValue(pullRequestArm, "lane_files")).toBe("");
    expect(laneValue(fullArm, "lane_grep")).toBe("");
    expect(laneValue(fullArm, "lane_files")).toBe("");
    const subset = rowsOfListing(await lane);
    const full = new Set(rowsOfListing(await fullSelection).map(rowKey));
    expect(subset.length).toBeGreaterThan(0);
    expect(subset.filter((row) => !full.has(rowKey(row))).map(rowKey)).toEqual([]);
  },
  rowLimit("listing")
);

test(
  "the full lane covers all four ask-card specs across Chromium and iPhone",
  async () => {
    expect(askCardCommand.slice(0, 4)).toEqual([
      "playwright",
      "test",
      "--config",
      "e2e/playwright.config.ts",
    ]);
    const files = [
      "ask-card-rewrite.e2e.ts",
      "ask-card-define.e2e.ts",
      "ask-card-menu.e2e.ts",
      "ask-card-quote.e2e.ts",
    ];
    const projects = ["chromium", "iphone"];
    const askCard = rowsOfListing(await askCardSelection);
    expect([...new Set(askCard.map((row) => row.project))].sort()).toEqual([...projects].sort());
    expect([...new Set(askCard.map((row) => row.file))].sort()).toEqual([...files].sort());
    const full = rowsOfListing(await fullSelection);
    for (const project of projects) {
      for (const file of files) {
        const expected = askCard.filter((row) => row.project === project && row.file === file);
        expect(
          full
            .filter((row) => row.project === project && row.file === file)
            .map(rowKey)
            .sort()
        ).toEqual(expected.map(rowKey).sort());
      }
    }
  },
  rowLimit("listing")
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

/** The layout job's browser-step script, whose Playwright selection the row below lists. */
const layoutSuiteScript = readFileSync(
  new URL("../../../../.github/scripts/dispatch-browser-layout-suite.sh", import.meta.url),
  "utf8"
);

// The complete nesting-layout specs run in the full lane's layout job, beside the regular
// shards. The full and pull-request lanes are listed whole with the shard script's own projects;
// a row a lane lacks is on none of its legs. The layout job is listed with its script's own
// selection, and only once the four listings this file starts at its top have ended, fulfilled or
// rejected, so the file holds no more listings at once than they do.
test(
  "no regular shard lane holds a nesting-layout row, and the layout job lists each once",
  async () => {
    await Promise.allSettled([lane, defaultSelection, fullSelection, askCardSelection]);
    const selection = /--project=(\S+)\s*(?:\\\r?\n)?\s+'([^']+)'/.exec(layoutSuiteScript);
    expect(selection, "the layout suite's --project and file filter").not.toBeNull();
    const [, project = "", filter = ""] = selection ?? [];
    const layout = rowsOfListing(
      await listing(import.meta.url, "e2e/playwright.config.ts", {}, [
        `--project=${project}`,
        filter,
      ])
    );
    const inLayoutFile = (row: Pick<ListedRow, "file">) => nestingLayoutSpecs.test(row.file);
    expect(layout.length).toBeGreaterThan(0);
    expect(
      layout.filter((row) => !inLayoutFile(row) || row.project !== project).map(rowKey)
    ).toEqual([]);
    expect(layout.some((row) => row.file.endsWith("deep-layout.e2e.ts"))).toBe(true);
    expect(layout.some((row) => row.file.endsWith("shallow-layout.e2e.ts"))).toBe(true);
    expect(layout.some((row) => row.file.endsWith("margin-ask-layout.e2e.ts"))).toBe(true);
    expect(new Set(layout.map(rowKey)).size).toBe(layout.length);
    const everyListed = rowsOfListing(await defaultSelection);
    expect(
      everyListed.filter(inLayoutFile).map(rowKey).sort(),
      "the layout job's rows against every row of its specs in the default selection"
    ).toEqual(layout.map(rowKey).sort());
    for (const [name, listed] of [
      ["the full lane", fullSelection],
      ["the pull-request lane", lane],
    ] as const) {
      const rows = rowsOfListing(await listed);
      expect(rows.length, `${name}'s rows`).toBeGreaterThan(0);
      expect(
        rows.filter((row) => inLayoutFile(row) || row.project === project).map(rowKey),
        `${name}'s rows that belong to the layout job`
      ).toEqual([]);
    }
  },
  // The four listings started at the top of this file, together, then the layout job's own.
  rowLimit("listing", "listing")
);
