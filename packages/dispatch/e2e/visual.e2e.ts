/** The visual review: one row per page of `e2e/review-routes.ts`'s shot set, each compared
 *  against a committed baseline in light and in dark. The accessibility layer
 *  (`e2e/accessibility.e2e.ts`) reads the same corpus and the same readiness locators, so a
 *  finding of one layer is a finding about the page the other shot.
 *
 *  TWO PROJECTS, ONE FILE. The desktop rows run in the `visual` project at 1280x800; the pages a
 *  phone width rearranges run again, in the `visual-phone` project's iPhone 13 viewport, and
 *  their titles carry ` @phone` - the tag the suite already selects phone rows by. That project
 *  greps the tag and `visual` inverts it (e2e/playwright.config.ts), so each row runs under
 *  exactly one project and each project writes into its own `__screenshots__` directory.
 *
 *  WHERE IT RUNS. `//packages/dispatch:e2e_visual` uses Chromium and fonts that Bazel extracts
 *  from the pinned Playwright image. `e2e/visual-run.sh` runs that image manually. Both provide the
 *  shared seed; a plain `bun run e2e` selects these rows but does not provide that seed,
 *  so the rows skip themselves.
 *
 *  WHAT IT MAY IMPORT. Nothing that reaches `./psql`: not `./seed`, not `./review-seed`, not
 *  `./delivery-seed`. The image carries no `psql` binary. `e2e/visual-seed.ts` runs on the host
 *  before the container starts, writes the corpus and saves its ids as JSON, and
 *  `DISPATCH_E2E_VISUAL_SEED` names that file here. `./review-routes` imports Playwright's types
 *  and `./two-builds-routes`'s route paths, from a module of data whose one import,
 *  `web/src/route-data.ts`, imports nothing, and `./users` reaches no further than `./api` and the
 *  harness ports, so both are safe.
 *
 *  ONE SEED FOR THE WHOLE FILE. No row resets the database or seeds it. Every row draws the
 *  corpus the host wrote once, so a write could change what later rows draw. Each row signs in
 *  and navigates afresh. The seed writes the broadcast page's read of its replies and the Spec
 *  tab's read of the spec first, so repeating either mark changes nothing (`e2e/review-seed.ts`).
 *  The guard stops other writes to `/api/` and `/auth/` and records them (`guardSharedCorpus`,
 *  `e2e/visual-guard.ts`). It drops document socket frames that would change the document or
 *  that it cannot read. It counts repeats and changes to derived attributes instead of naming
 *  them as writes.
 *  On the live socket it drops and records frames other than subscribes and unsubscribes.
 *  It also drops subscribes of unlisted view kinds and records those kinds. The row fails if the
 *  guard records a stopped write or finds an unlisted API read, sign-in read or live view kind.
 *
 *  WHAT WOULD DRIFT BETWEEN TWO RUNS OF ONE PAGE, and what is done about each:
 *
 *  - The clock. `/` and `/agents` draw relative times ("2 minutes ago") that move with the gap
 *    between the seed and the shot, and `<EarlierApproval>` draws the seeded day's own date.
 *    Nothing else in this suite freezes a clock for a whole page; `page.clock.install()` is used
 *    by rows that drive time themselves. Here each row installs it a minute after the moment
 *    `e2e/visual-seed.ts` wrote the corpus (`seededAt`), so every relative label reads the same
 *    gap on every run - a fixed literal would drift against a corpus written at wall-clock time.
 *    The day headings ("Today", "Yesterday") read that same clock, so the seed is written on one
 *    UTC day with the rows' reach after it (`e2e/visual-day.ts`) and the rows draw in UTC.
 *    The `<time>` elements (`web/src/features/refs/Timestamp.tsx`, `web/src/features/inbox/
 *    Inbox.tsx`, `web/src/features/ask-body/EarlierApproval.tsx`) are painted over as well, by the
 *    page itself (`e2e/visual-time.css`; the mask list below says why that is not a mask). The
 *    cost is that the text of a timestamp is in no baseline; its place, its size and the layout
 *    around it still are.
 *  - Animations. `toHaveScreenshot` disables CSS animations, CSS transitions and Web Animations
 *    by default (`animations: "disabled"`), so no option is passed for them.
 *  - The 150 ms colour ease. `web/src/styles.css:51-57` transitions `color`, `background-color`
 *    and `border-color` on every button and link, so the frames right after `emulateMedia`
 *    switches the scheme are mid-ease. Two things cover it: the assertion waits until two
 *    consecutive screenshots are identical before it compares, and a finite transition is
 *    fast-forwarded to completion by the default above.
 *  - The caret and the focus ring. No row clicks, types or focuses anything: it signs in,
 *    navigates and waits. A page that focuses an element of its own on load draws the same ring
 *    in the baseline and in the comparison, and a page with no focus in a text field draws no
 *    caret. That is why the shot is taken with `caret: "initial"` rather than with
 *    `toHaveScreenshot`'s default of `caret: "hide"`: the default is not a way of reading the
 *    page but a WRITE to it. It sets `caret-color: transparent !important` on every `input`,
 *    `textarea` and `[contenteditable]` of the page before each shot and takes it off again after
 *    (`hideCaret`, playwright-core/lib/coreBundle.js), and that write repaints what it lands on.
 *  - Scrollbars. Headless Chromium is launched with `--hide-scrollbars`
 *    (`playwright-core/lib/coreBundle.js`), so no scrollbar is in any capture. The shot is
 *    `fullPage`, the whole scrollable page rather than whatever part of it the window is
 *    scrolled to, so a scroll position is in no baseline either, and a change below the fold is
 *    reviewed like one above it. Each project pins its viewport, so the width and every layout
 *    breakpoint are fixed and only the page's own height follows its content.
 *  - Lazy chunks, a pending query, a document still connecting, a reference still resolving, and
 *    the rail's Inbox number while a read mark the page wrote is still reaching it. One wait
 *    covers them all: `waitForRouteSettled` (e2e/review-routes.ts), which the accessibility
 *    layer calls too, so no baseline is of a skeleton, of a route whose chunk is still coming or
 *    of a page that is still filling itself in.
 *  - The rail's Inbox number after that wait. CI drew a value that a host run of the same seed
 *    never reaches, so the rail's Inbox entry is masked (the mask list below says what was
 *    measured).
 *
 *  @stack real it compares a page against a committed baseline with pinned Chromium and fonts
 */
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { type Browser, expect, test } from "@playwright/test";

import { setLiveSessions } from "./agents";
import { nextFrames, settledPageHeight, settledScrollTop } from "./frames";
import {
  listedRequests,
  phoneShotRoutes,
  type ReviewedRoute,
  type ReviewSeed,
  railInboxLink,
  type SeededReadMarks,
  shotRoutes,
  topBarInboxBadge,
  type VisualSeed,
  waitForRouteSettled,
} from "./review-routes";
import { withAlice } from "./users";
import { CLOCK_AFTER_SEED_MS } from "./visual-day";
import {
  CORPUS_WRITE_MESSAGE,
  guardSharedCorpus,
  UNLISTED_READ_MESSAGE,
  unlistedShotReads,
  unlistedShotViews,
} from "./visual-guard";
import { reviewSessions } from "./workspace";

const SCHEMES = ["light", "dark"] as const;

const TOUCH_HEIGHT_READS = 5;

const TOUCH_SCREENS = 8;

const TIME_PAINT = fileURLToPath(new URL("./visual-time.css", import.meta.url));

const seedPath = process.env.DISPATCH_E2E_VISUAL_SEED;

const SKIP_REASON =
  "Run `bazel test //packages/dispatch:e2e_visual` or `e2e/visual-run.sh` from " +
  "packages/dispatch to supply the pinned browser and shared seed.";

test.beforeAll(async () => {
  if (seedPath === undefined) return;
  await setLiveSessions(reviewSessions);
});

function readVisualSeed(path: string): VisualSeed {
  const seed = JSON.parse(readFileSync(path, "utf8")) as Omit<ReviewSeed, "readMarks"> & {
    readonly readMarks?: SeededReadMarks;
    readonly seededAt?: string;
  };
  const { readMarks, seededAt } = seed;
  if (seededAt === undefined) {
    throw new Error(
      `${path}, which DISPATCH_E2E_VISUAL_SEED names, carries no \`seededAt\`, so this row ` +
        "cannot pin its page clock and every relative label it shot would move with the run's " +
        "pace. `e2e/visual-seed.ts` writes that field on every seed."
    );
  }
  if (readMarks === undefined) {
    throw new Error(
      `${path}, which DISPATCH_E2E_VISUAL_SEED names, carries no \`readMarks\`, so this row's ` +
        "guard would let its page write no read mark again and fail it on the seed's own. " +
        "`e2e/visual-seed.ts` writes that field on every seed."
    );
  }
  return { ...seed, readMarks, seededAt };
}

async function shoot(browser: Browser, route: ReviewedRoute): Promise<void> {
  if (seedPath === undefined) {
    test.skip(true, SKIP_REASON);
    return;
  }
  const seed = readVisualSeed(seedPath);
  await withAlice(browser, async (page) => {
    const writes = await guardSharedCorpus(page, seed.readMarks);
    await page.clock.install({ time: new Date(Date.parse(seed.seededAt) + CLOCK_AFTER_SEED_MS) });
    await page.goto(route.path(seed));
    // Read the live context's pointer rather than the row's name. The layout uses this query.
    const touchViewport = (await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches))
      ? page.viewportSize()
      : null;
    for (const colorScheme of SCHEMES) {
      await page.emulateMedia({ colorScheme });
      await waitForRouteSettled(page, route, listedRequests(page));
      const screenshotOptions = {
        caret: "initial" as const,
        mask: [
          page
            .locator("header")
            .filter({ has: page.getByText(/^Generated /) })
            .last(),
          page.getByText(/, as of /),
          railInboxLink(page),
          topBarInboxBadge(page),
        ],
        stylePath: TIME_PAINT,
        threshold: 0,
        maxDiffPixels: 20,
        timeout: 0,
      };
      const name = `${route.name}-${colorScheme}.png`;
      if (touchViewport === null) {
        await expect.soft(page).toHaveScreenshot(name, { fullPage: true, ...screenshotOptions });
        continue;
      }

      const heights: number[] = [];
      if (route.phoneCapture !== "scroll") {
        let held = false;
        try {
          let height = await settledPageHeight(page);
          heights.push(height);
          for (let read = 1; read <= TOUCH_HEIGHT_READS; read++) {
            await page.setViewportSize({ width: touchViewport.width, height });
            const grown = await settledPageHeight(page);
            heights.push(grown);
            if (grown === height) {
              held = true;
              break;
            }
            height = grown;
          }
          if (held) await expect.soft(page).toHaveScreenshot(name, screenshotOptions);
        } finally {
          await page.setViewportSize(touchViewport);
        }
        if (held) {
          test.info().annotations.push({
            description: `${name}: heights ${heights.join(", ")} px; one shot of the whole page`,
            type: "touch shot",
          });
          continue;
        }
      }
      const pageHeight = await settledPageHeight(page);
      const screens = Math.ceil(pageHeight / touchViewport.height);
      test.info().annotations.push({
        description: `${name}: ${heights.length ? `heights ${heights.join(", ")} px did not hold; ` : ""}${screens} screens of a ${pageHeight} px page`,
        type: "touch shot",
      });
      if (screens > TOUCH_SCREENS) {
        throw new Error(
          `${name}: a ${pageHeight} px page takes ${screens} screens, more than ${TOUCH_SCREENS}`
        );
      }
      for (let screen = 1; screen <= screens; screen++) {
        const top = Math.min(
          (screen - 1) * touchViewport.height,
          pageHeight - touchViewport.height
        );
        await page.evaluate((y) => window.scrollTo(0, y), top);
        await settledScrollTop(page);
        await nextFrames(page);
        await expect
          .soft(page)
          .toHaveScreenshot(`${route.name}-${colorScheme}-${screen}.png`, screenshotOptions);
      }
      await page.evaluate(() => window.scrollTo(0, 0));
      await settledScrollTop(page);
    }
    expect(
      [...unlistedShotReads(writes.reads), ...unlistedShotViews(writes.views)],
      UNLISTED_READ_MESSAGE
    ).toEqual([]);
    expect(writes.stopped, CORPUS_WRITE_MESSAGE).toEqual([]);
  });
}

for (const route of shotRoutes) {
  // SLOW(>=2s): a sign-in, a navigation, and a screenshot comparison in each of two schemes.
  test(`${route.name} matches its baseline in light and dark`, async ({ browser }) => {
    await shoot(browser, route);
  });
}

for (const route of phoneShotRoutes) {
  // SLOW(>=2s): a sign-in, a navigation, and a screenshot comparison in each of two schemes.
  test(`${route.name} matches its phone baseline in light and dark @phone`, async ({ browser }) => {
    await shoot(browser, route);
  });
}
