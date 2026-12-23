/** The accessibility layer: every page of `e2e/review-routes.ts`'s scanned set, in light and in
 *  dark, read by axe at WCAG 2.0 and 2.1 level A and AA. The rows are untagged, so only the
 *  `chromium` project runs them and the pass reaches every pull request
 *  (e2e/playwright.config.ts).
 *
 *  A row fails on any serious or critical violation `e2e/accessibility-exclusions.ts` does not
 *  cover, and each (route, scheme) prints one `A11Y …` line to stdout, so the shard legs' own job
 *  logs carry the counts and the run's report carries the whole axe result as an attachment.
 *
 *  @stack real three of its scanned routes wait on the live document's connected status, which the
 *  Yjs socket alone gives */
import AxeBuilder from "@axe-core/playwright";

import { type AccessibilityExclusion, accessibilityExclusions } from "./accessibility-exclusions";
import { expectSeedKept, guardBlockSeed, seedOncePerBlock } from "./block-seed";
import { expectTimeout } from "./expect-timeout";
import {
  listedRequests,
  type ReviewedRoute,
  type ReviewSeed,
  readOnlyRowRequests,
  scannedRoutes,
  waitForRouteSettled,
} from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { expect, test } from "./test";
import { withAlice } from "./users";

/** WCAG 2.0 and 2.1, levels A and AA: the tags the plan names, and the ones a reviewer of this
 *  dashboard is held to. Axe's best-practice rules are not in it, since a best practice is not a
 *  conformance failure and this gate refuses a pull request. */
const AXE_TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"];

/** Both schemes are read inside one row rather than in a row each. Measured on three routes of
 *  differing weight, one row per route costs 15.0 s against 19.2 s for one row per route and
 *  scheme - a reset, a seed and a sign-in paid once instead of twice - and nothing is lost,
 *  since every report line and every failure names its scheme. */
const SCHEMES = ["light", "dark"] as const;

/** The four impacts axe reports, worst first. */
type Impact = "critical" | "serious" | "moderate" | "minor";

/** What this worker process scanned, and which entries its scans matched. `test.afterAll` reads
 *  both: an entry whose route this process scanned, and which nothing matched, is stale, and a
 *  stale entry would hide the regression it once accepted.
 *
 *  The check is a hook and not a final row because no row can see the run. Most rows are in four
 *  blocks seeded once (below), each of which the shard job places as one group
 *  (e2e/shard-split.ts) and one worker runs in order, but a row that fails ends that worker and
 *  the rows after it run in a new one: a final row would sit in one process and judge entries
 *  whose routes another process ran. `afterAll` runs once in each worker, after the rows that
 *  worker ran, which is exactly the set it can judge - and judging only the routes this process
 *  scanned is what keeps a worker that ran none of an entry's route from failing for it. */
const scannedHere = new Set<string>();
const matchedHere = new Set<string>();

/** The key a finding and an entry meet on: the axe rule, the route, and the node's selector.
 *  One spelling of it, because the stale check below reads the joined string as the entry's
 *  identity and a finding that matched has to have written that same string. */
function keyOf(rule: string, route: string, selector: string): string {
  return `${rule} ${route} ${selector}`;
}

/** An entry's own key, which is what `matchedHere` holds and what the stale check looks for. */
function exclusionKey(exclusion: AccessibilityExclusion): string {
  return keyOf(exclusion.rule, exclusion.route, exclusion.selector);
}

/** Every entry's key, built once: a serious or critical finding is excluded exactly when its
 *  own key is in here. */
const excludedKeys = new Set(accessibilityExclusions.map(exclusionKey));

/** The scanned routes whose page writes to the corpus as it is read, a write the seed does not
 *  hold: the Conversation tab moves the reader's read mark of the issue as it is read
 *  (`ConversationTab.tsx`), which the block's write check caught. Each such row seeds a corpus of
 *  its own and reads its Inbox number by the quiet window, as every row did before the block. */
const WRITING_ROUTES: Record<string, true> = { "issue-conversation": true };

/** One route's row: on `corpus`, the block's one seed, where the route only reads it, else on a
 *  seed of the row's own. */
function scanRow(route: ReviewedRoute, corpus: (() => ReviewSeed) | undefined): void {
  // SLOW(>=2s): a sign-in and two axe scans of a drawn page, and in a row of its own a database
  // reset and the review corpus.
  test(`${route.name} has no serious or critical accessibility violation in light or dark`, async ({
    browser,
  }, testInfo) => {
    // The seed's waits give up at the bound the rows' own assertions use.
    const seed = corpus?.() ?? (await seedReviewRoutes({ boundMs: expectTimeout }));
    await withAlice(browser, async (page) => {
      const writes = corpus === undefined ? undefined : await guardBlockSeed(page, seed.readMarks);
      await page.goto(route.path(seed));
      // `styles.css` eases `color`, `background-color` and `border-color` over 150ms on every
      // button and link, and axe's `color-contrast` rule reads `getComputedStyle`, so a scan
      // that starts right after the scheme switch below reads colours part-way through the
      // ease: a real dark-mode contrast regression passes on one run and a false serious
      // finding appears on the next. Measured on `issue-spec`, the page's colours keep moving
      // for ~150ms after the switch while `waitForRouteSettled` returns in 60-140ms, so the
      // scan lands inside the ease; with this sheet the first frame after a switch already
      // holds the settled colours. It is the same answer the visual layer gets from
      // `toHaveScreenshot`'s own `animations: "disabled"` (`e2e/visual.e2e.ts`). Waiting for
      // `document.getAnimations()` to empty was the other way, and is not this one: it pays
      // the full ease on every scheme of every route, and it never empties on a page holding
      // an `animate-pulse` skeleton, which runs forever. `e2e/theme.stub.e2e.ts` polls the one
      // colour it asserts, which a scan of every colour on the page cannot do.
      await page.addStyleTag({
        content: "*, *::before, *::after { transition: none !important; }",
      });
      const failures: string[] = [];
      for (const colorScheme of SCHEMES) {
        await page.emulateMedia({ colorScheme });
        // Before the scan, so axe reads the page a reader reads and never a loading skeleton,
        // a 404 or a page still resolving itself: the first two would pass with no findings at
        // all, and the third would report findings about a state no reader sees
        // (`waitForRouteSettled`).
        await waitForRouteSettled(
          page,
          route,
          corpus === undefined ? listedRequests(page) : readOnlyRowRequests(page)
        );
        // Legacy mode runs `axe.run` in this page. By default @axe-core/playwright (4.14.0's
        // `analyze`) runs `axe.runPartial` here, then opens a blank page in the context, loads
        // axe-core into it, hands it the partial results as JSON and runs `axe.finishRun` there:
        // a page opened and closed for every scan, two to a row. The two ways differ only on a
        // cross-origin frame, which legacy mode does not read, and the dashboard's pages hold no
        // frame (below). A route whose page gains a cross-origin frame drops legacy mode, or axe
        // reads nothing inside that frame.
        const results = await new AxeBuilder({ page })
          .withTags(AXE_TAGS)
          .setLegacyMode(true)
          .analyze();
        await testInfo.attach(`axe ${route.name} ${colorScheme}.json`, {
          body: JSON.stringify(results, null, 2),
          contentType: "application/json",
        });

        // One count per impact, counted by node and not by rule: a rule that fires in twelve
        // places is twelve things to fix, and a regression that adds one place moves the number.
        const counts: Record<Impact, number> = { critical: 0, minor: 0, moderate: 0, serious: 0 };
        for (const violation of results.violations) {
          for (const node of violation.nodes) {
            // A node's own impact where axe gave it one, else its rule's. Axe leaves both unset
            // only where it cannot judge the node, and such a node is counted minor rather than
            // gated on: this layer refuses a pull request, so a finding whose impact axe does
            // not name is reported, never enforced.
            const impact = node.impact ?? violation.impact ?? "minor";
            counts[impact] += 1;
            if (impact !== "serious" && impact !== "critical") continue;
            // `target` is one selector per frame, outermost first; the dashboard's pages hold no
            // frame, so this is one selector in practice and a nested one reads as its path.
            const selector = node.target
              .map((part) => (Array.isArray(part) ? part.join(" ") : String(part)))
              .join(" ");
            const key = keyOf(violation.id, route.name, selector);
            if (excludedKeys.has(key)) {
              matchedHere.add(key);
            } else {
              failures.push(
                `${violation.id} (${impact}) on ${route.name} in ${colorScheme} at ${selector}`
              );
            }
          }
        }
        console.log(
          `A11Y route=${route.name} scheme=${colorScheme} critical=${counts.critical} ` +
            `serious=${counts.serious} moderate=${counts.moderate} minor=${counts.minor}`
        );
      }
      // After both scans, so an entry is judged stale only against a route this process really
      // read, and a row that failed before it scanned leaves nothing behind to judge.
      scannedHere.add(route.name);
      // Before the findings, so a row whose page wrote names the write rather than what its
      // stopped write left on the page.
      if (writes !== undefined) expectSeedKept(writes);
      expect(
        failures,
        "serious or critical axe violations no entry of e2e/accessibility-exclusions.ts covers"
      ).toEqual([]);
    });
  });
}

/** How many blocks the rows that only read the corpus are dealt into: one for each of the four
 *  workers a target of the shard lane runs (packages/dispatch/browser-groups.bzl). A block runs
 *  in one worker, in order, so one block held the file's whole scan on one worker while the other
 *  three started the target's next files, and those files' rows ran beside it. Dealt in order into
 *  four blocks of at most a quarter each, the rows fill the four workers at once, as before the
 *  blocks, when Playwright packed the rows of this file (which has an `afterAll`) into groups of
 *  that size itself (`createTestGroups`, Playwright 1.64.1's lib/runner/index.js:2443-2450).
 *  Each block seeds once. */
const BLOCKS = 4;

// Every other row reads one review corpus, seeded once for its block (`seedOncePerBlock`): the
// seed writes the read marks its pages write as they draw (`markWhatTheShotPagesRead`), and the
// guard stops any other write a row's page sends, over HTTP or a socket, and fails that row by
// name (`guardBlockSeed`, `expectSeedKept`), so no row scans another row's write.
const readingRoutes = scannedRoutes.filter((route) => WRITING_ROUTES[route.name] !== true);
const perBlock = Math.ceil(readingRoutes.length / BLOCKS);
for (let block = 0; block < BLOCKS; block += 1) {
  test.describe(() => {
    const corpus = seedOncePerBlock(() => seedReviewRoutes({ boundMs: expectTimeout }));
    for (const route of readingRoutes.slice(block * perBlock, (block + 1) * perBlock)) {
      scanRow(route, corpus);
    }
  });
}
for (const route of scannedRoutes) {
  if (WRITING_ROUTES[route.name] === true) scanRow(route, undefined);
}

test.afterAll(() => {
  const stale = accessibilityExclusions
    .filter(
      (exclusion) => scannedHere.has(exclusion.route) && !matchedHere.has(exclusionKey(exclusion))
    )
    .map(exclusionKey);
  expect(
    stale,
    "entries of e2e/accessibility-exclusions.ts whose route was scanned and which matched nothing"
  ).toEqual([]);
});
