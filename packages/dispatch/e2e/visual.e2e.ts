/** @stack real it compares a page against a committed baseline with pinned Chromium and fonts
 */
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { type Browser, expect, type Page, test } from "@playwright/test";

import {
  expectPartsDrawn,
  fitWholeThread,
  openPartsPane,
  partsView,
  seedParts,
} from "./agent-view-parts";
import { PARTS_SESSION_ID, partsConversation } from "./agent-view-parts.frames";
import { setLiveSessions } from "./agents";
import { publishAgentStreamFrame } from "./api";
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
import { reviewSessions, reviewSessionsSeenAt } from "./workspace";

const SCHEMES = ["light", "dark"] as const;

const TOUCH_HEIGHT_READS = 5;

const TOUCH_SCREENS = 8;

const TIME_PAINT = fileURLToPath(new URL("./visual-time.css", import.meta.url));

const PIXEL_BOUNDS = { maxDiffPixels: 20, threshold: 0 } as const;

const seedPath = process.env.DISPATCH_E2E_VISUAL_SEED;

const SKIP_REASON =
  "Run `bazel test //packages/dispatch:e2e_visual` or `e2e/visual-run.sh` from " +
  "packages/dispatch to supply the pinned browser and shared seed.";

test.beforeAll(async () => {
  if (seedPath === undefined) return;
  await setLiveSessions(reviewSessionsSeenAt(Date.parse(readVisualSeed(seedPath).seededAt)));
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
        ...PIXEL_BOUNDS,
        timeout: 0,
      };
      const name = `${route.name}-${colorScheme}.png`;
      if (touchViewport === null) {
        if (route.name === "done") {
          const times = await page
            .locator("[data-ask-record] [data-ask-answer-result] + time")
            .evaluateAll((nodes) =>
              nodes.map((node) => ({
                width: Math.round(
                  node.closest('[data-testid="inbox-pane"]')?.getBoundingClientRect().width ?? 0
                ),
                lines: node.getClientRects().length,
              }))
            );
          expect
            .soft(times, `Done's 480 px pane keeps the answer time together in ${colorScheme}`)
            .toEqual([{ width: 480, lines: 1 }]);
        }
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

async function shootParts(browser: Browser, layout: PartsLayout): Promise<void> {
  if (seedPath === undefined) {
    test.skip(true, SKIP_REASON);
    return;
  }
  const now = Date.now();
  const conversation = partsConversation(now);
  await seedParts(conversation, "several", reviewSessions);
  try {
    await withAlice(browser, async (page) => {
      await page.clock.setFixedTime(now);
      if (layout === "pane") {
        await openPartsPane(page);
      } else {
        if (layout === "wide") {
          const viewport = page.viewportSize();
          if (viewport === null) throw new Error("the page has no viewport to widen");
          await page.setViewportSize({ height: viewport.height, width: 1_600 });
        }
        await page.goto(`/agents/${PARTS_SESSION_ID}/live`);
      }
      await expectPartsDrawn(page, conversation);
      await shootPartsState(page, layout, "running");
      await publishAgentStreamFrame(PARTS_SESSION_ID, { ...conversation.oneRunning });
      for (const frame of conversation.ending) {
        await publishAgentStreamFrame(PARTS_SESSION_ID, { ...frame });
      }
      await expect(partsView(page).locator('[data-message-id="u3"]')).toBeVisible();
      await shootPartsState(page, layout, "ended");
    });
  } finally {
    await setLiveSessions(reviewSessionsSeenAt(Date.parse(readVisualSeed(seedPath).seededAt)));
  }
}

type PartsLayout = "pane" | "wide" | "phone";

async function shootPartsState(
  page: Page,
  layout: PartsLayout,
  state: "running" | "ended"
): Promise<void> {
  await fitWholeThread(page);
  for (const colorScheme of SCHEMES) {
    await page.emulateMedia({ colorScheme });
    const name = `agent-view-parts-${layout}-${state}-${colorScheme}.png`;
    const options = { ...PIXEL_BOUNDS, stylePath: TIME_PAINT };
    if (layout !== "phone") {
      await expect.soft(partsView(page)).toHaveScreenshot(name, options);
    } else {
      await expect
        .soft(page)
        .toHaveScreenshot(name, { ...options, mask: [topBarInboxBadge(page)] });
    }
  }
}

// SLOW(>=2s): the split view opened, its line dragged, and two states shot in each of two schemes.
test("agent-view-parts in a 390 px pane matches its baselines in light and dark", async ({
  browser,
}) => {
  await shootParts(browser, "pane");
});

// SLOW(>=2s): a view 1600 px wide with its activity pane, two states shot in each of two schemes.
test("agent-view-parts with its activity pane matches its baselines in light and dark", async ({
  browser,
}) => {
  await shootParts(browser, "wide");
});

// SLOW(>=2s): two states of the parts page shot in each of two schemes at a phone's width.
test("agent-view-parts on a phone matches its baselines in light and dark @phone", async ({
  browser,
}) => {
  await shootParts(browser, "phone");
});
