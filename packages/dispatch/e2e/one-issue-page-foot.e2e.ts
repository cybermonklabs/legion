/** @stack real the floats are a write Dispatch refuses and the builds every live process serves, on
 *  the margin issue the foot sweep seeds */
import {
  discardPending,
  dismissBanner,
  openWithFloats,
  routeFloats,
  updateBanner,
} from "./foot-floats";
import { MARGIN_WORDS, marginSeed } from "./foot-sweep.seeds";
import { withIssuePage } from "./issue-page-option";
import { pendingWrites } from "./keyed-writes";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

test.use({ seededByBlock: true });

const SIZES = [
  { height: 900, width: 1440 },
  { height: 768, width: 1024 },
  { height: 844, width: 390 },
] as const;

interface EndReading {
  readonly details: number | null;
  readonly height: number;
  readonly last: number;
  readonly place: number | null;
}

async function readEnd(page: Page): Promise<EndReading> {
  return page.evaluate(async (lastWords) => {
    window.scrollTo(0, document.documentElement.scrollHeight);
    await new Promise<void>((done) =>
      requestAnimationFrame(() => requestAnimationFrame(() => done()))
    );
    const body = document.querySelector('[data-testid="issue-body"]');
    const walk = document.createTreeWalker(body ?? document.body, NodeFilter.SHOW_TEXT);
    const words = document.createRange();
    for (let text = walk.nextNode(); text !== null; text = walk.nextNode()) {
      if (text.textContent?.includes(lastWords)) words.selectNodeContents(text);
    }
    const shell = document.querySelector<HTMLElement>('[data-testid="desktop-margin-shell"]');
    const box = shell?.getBoundingClientRect();
    const docked =
      shell !== null &&
      box !== undefined &&
      box.height > 0 &&
      shell.closest("[data-details-dock]") !== null;
    return {
      details: docked ? Math.round(box.top) : null,
      height: document.documentElement.scrollHeight,
      last: Math.round(words.getBoundingClientRect().bottom + window.scrollY),
      place: docked ? Number.parseFloat(getComputedStyle(shell).top) || 0 : null,
    };
  }, MARGIN_WORDS.at(-1) ?? "");
}

async function steadyEnd(page: Page): Promise<EndReading> {
  let before = await readEnd(page);
  for (let read = 0; read < 30; read += 1) {
    await page.waitForTimeout(100);
    const now = await readEnd(page);
    if (JSON.stringify(now) === JSON.stringify(before)) return now;
    before = now;
  }
  return before;
}

const named = ({ height, width }: { height: number; width: number }) => `${width}x${height}`;

// SLOW(>=2s): the margin issue read at three sizes with both floats, and again once they are gone.
test("the new issue page's end room for the floats stands inside the row of the docked Details: the floats leave end room, and the docked Details keeps its top at the end of the scroll @foot", async ({
  blockState,
  browser,
}) => {
  const { refused, reviewed } = await blockState(marginSeed);
  const context = await asUser(browser, "alice");
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await routeFloats(page, refused);
    await openWithFloats(page, refused, `/issues/${reviewed}/conversation`);
    await expect(page.locator("[data-issue-page]")).toContainText(MARGIN_WORDS.at(-1) ?? "");
    await expect(pendingWrites(page)).toBeVisible();
    await expect(updateBanner(page)).toBeVisible();
    const withFloats = new Map<string, EndReading>();
    for (const size of SIZES) {
      await page.setViewportSize(size);
      withFloats.set(named(size), await steadyEnd(page));
    }
    await discardPending(page);
    await dismissBanner(page);
    for (const size of SIZES) {
      await page.setViewportSize(size);
      const bare = await steadyEnd(page);
      const floats = withFloats.get(named(size));
      console.log(
        `FOOT-MEASURE ${named(size)} floats ${JSON.stringify(floats)} none ${JSON.stringify(bare)}`
      );
      expect
        .soft(floats?.height ?? 0, `${named(size)}: the floats left no end room`)
        .toBeGreaterThan(bare.height);
      if (floats?.details != null && floats.place !== null) {
        expect
          .soft(floats.details, `${named(size)}: the docked Details stands above its place`)
          .toBeGreaterThanOrEqual(floats.place - 1);
      }
    }
    expect.soft(false, "FOOT-PROBE: fail once so the run prints the measurement").toBe(true);
  } finally {
    await context.close();
  }
});
