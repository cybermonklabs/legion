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
import { listedRequests, scannedRoutes, waitForRouteSettled } from "./review-routes";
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
 *  The check is a hook and not a final row because no row can see the run. The shard job
 *  (.github/workflows/dispatch-browser.yaml) places this file's rows one by one, as it places
 *  every row of a fully parallel project (e2e/shard-split.ts), so they may land on any of its
 *  machines, and each machine's workers split its rows again: a final row would sit in one
 *  process and judge entries whose routes another process ran. `afterAll` runs once in each
 *  worker, after the rows that worker ran, which is exactly the set it can judge - and judging
 *  only the routes this process scanned is what keeps a worker that ran none of an entry's route
 *  from failing for it. */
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

for (const route of scannedRoutes) {
  // SLOW(>=2s): a database reset, the review corpus, a sign-in and two axe scans of a drawn page.
  test(`${route.name} has no serious or critical accessibility violation in light or dark`, async ({
    browser,
  }, testInfo) => {
    // The seed's waits have no bound of their own (`awaitFact`), so a slow machine slows the seed
    // and fails nothing. This row's own timeout is what ends a seed that never settles: the poll
    // has no deadline of its own either, so it fails a quarter-second before that timeout,
    // naming the seed, and the abort then stops the seed's waits, so none of its writes reaches
    // the next row's database.
    const stopSeed = new AbortController();
    const seeding = seedReviewRoutes({
      boundMs: Number.POSITIVE_INFINITY,
      signal: stopSeed.signal,
    });
    let seedSettled = false;
    seeding.then(
      () => {
        seedSettled = true;
      },
      () => {
        seedSettled = true;
      }
    );
    try {
      await expect
        .poll(() => seedSettled, {
          intervals: [100],
          message: "the review corpus (seedReviewRoutes) did not finish seeding",
          timeout: 0,
        })
        .toBe(true);
    } finally {
      if (!seedSettled) stopSeed.abort();
    }
    const seed = await seeding;
    await withAlice(browser, async (page) => {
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
        await waitForRouteSettled(page, route, listedRequests(page));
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
      expect(
        failures,
        "serious or critical axe violations no entry of e2e/accessibility-exclusions.ts covers"
      ).toEqual([]);
    });
  });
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
