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

const AXE_TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"];

const SCHEMES = ["light", "dark"] as const;

type Impact = "critical" | "serious" | "moderate" | "minor";

const scannedHere = new Set<string>();
const matchedHere = new Set<string>();

function keyOf(rule: string, route: string, selector: string): string {
  return `${rule} ${route} ${selector}`;
}

function exclusionKey(exclusion: AccessibilityExclusion): string {
  return keyOf(exclusion.rule, exclusion.route, exclusion.selector);
}

const excludedKeys = new Set(accessibilityExclusions.map(exclusionKey));

const WRITING_ROUTES: Record<string, true> = { "issue-conversation": true };

async function seedUntilSettled(): Promise<ReviewSeed> {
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
  return seeding;
}

function scanRow(route: ReviewedRoute, corpus: (() => ReviewSeed) | undefined): void {
  // SLOW(>=2s): a sign-in and two axe scans of a drawn page, and in a row of its own a database
  test(`${route.name} has no serious or critical accessibility violation in light or dark`, async ({
    browser,
  }, testInfo) => {
    const seed = corpus?.() ?? (await seedUntilSettled());
    await withAlice(browser, async (page) => {
      const writes = corpus === undefined ? undefined : await guardBlockSeed(page, seed.readMarks);
      await page.goto(route.path(seed));
      await page.addStyleTag({
        content: "*, *::before, *::after { transition: none !important; }",
      });
      const failures: string[] = [];
      for (const colorScheme of SCHEMES) {
        await page.emulateMedia({ colorScheme });
        await waitForRouteSettled(
          page,
          route,
          corpus === undefined ? listedRequests(page) : readOnlyRowRequests(page)
        );
        const results = await new AxeBuilder({ page })
          .withTags(AXE_TAGS)
          .setLegacyMode(true)
          .analyze();
        await testInfo.attach(`axe ${route.name} ${colorScheme}.json`, {
          body: JSON.stringify(results, null, 2),
          contentType: "application/json",
        });

        const counts: Record<Impact, number> = { critical: 0, minor: 0, moderate: 0, serious: 0 };
        for (const violation of results.violations) {
          for (const node of violation.nodes) {
            const impact = node.impact ?? violation.impact ?? "minor";
            counts[impact] += 1;
            if (impact !== "serious" && impact !== "critical") continue;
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
      scannedHere.add(route.name);
      if (writes !== undefined) expectSeedKept(writes);
      expect(
        failures,
        "serious or critical axe violations no entry of e2e/accessibility-exclusions.ts covers"
      ).toEqual([]);
    });
  });
}

const BLOCKS = 4;

const readingRoutes = scannedRoutes.filter((route) => WRITING_ROUTES[route.name] !== true);
const perBlock = Math.ceil(readingRoutes.length / BLOCKS);
for (let block = 0; block < BLOCKS; block += 1) {
  test.describe(() => {
    const corpus = seedOncePerBlock(seedUntilSettled);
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
