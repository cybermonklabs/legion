/** @stack real Navigation and review controls remain reachable at non-default browser font sizes. */
import { SPLIT_WIDTH } from "./reading-pane";
import { type CDPSession, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

async function loadAtFont(
  page: Page,
  cdp: CDPSession,
  font: number,
  width: number
): Promise<{ at: string; main: Locator }> {
  const at = `at ${width} px with a ${font} px default font`;
  await cdp.send("Page.setFontSizes", { fontSizes: { fixed: 13, standard: font } });
  await page.setViewportSize({ height: 900, width });
  await page.goto("/");
  const main = page.getByTestId("main-content");
  await expect(main, `${at}: main`).toBeVisible();
  await expect
    .poll(() => page.evaluate(() => getComputedStyle(document.documentElement).fontSize), {
      message: `${at}: the root's font size`,
    })
    .toBe(`${font}px`);
  return { at, main };
}

// SLOW(>=2s): five page loads, each at its own font size and width.
// If this test fails because it is brittle, delete it.
test("a reader whose default font is 20 px or 12 px is drawn a way to the navigation at every width", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    const cdp = await context.newCDPSession(page);
    const seen: string[] = [];
    for (const [fontSize, width] of [
      [20, 1440],
      [20, 1300],
      [12, 1100],
      [16, 1440],
      [16, 1100],
    ] as const) {
      const { at } = await loadAtFont(page, cdp, fontSize, width);
      const ways = await page.evaluate(() => {
        const shown = (selector: string) =>
          [...document.querySelectorAll<HTMLElement>(selector)].some(
            (element) => element.checkVisibility() && element.getBoundingClientRect().width > 0
          );
        return {
          menu: shown('button[aria-label="Open navigation"]'),
          rail: shown('aside[aria-label="Collapsed sidebar"]'),
          sidebar: shown('aside[aria-label="Navigation"]:not([aria-modal])'),
        };
      });
      if (!(ways.menu || ways.rail || ways.sidebar)) seen.push(`${at}: ${JSON.stringify(ways)}`);
    }
    expect(
      seen,
      "the widths and fonts at which neither the Menu, the rail nor the sidebar is drawn"
    ).toEqual([]);
  } finally {
    await context.close();
  }
});

const LARGE_FONT = 20;
const MD = 48;
const XL = 80;

interface Edges {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

async function edgesOf(locator: Locator, what: string): Promise<Edges> {
  const box = await locator.boundingBox();
  if (box === null) throw new Error(`${what} is not drawn`);
  return { bottom: box.y + box.height, left: box.x, right: box.x + box.width, top: box.y };
}

function overlap(a: Edges, b: Edges): boolean {
  return (
    Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 &&
    Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1
  );
}

// SLOW(>=2s): four page loads at a 20 px default font, one at each width.
// If this test fails because it is brittle, delete it.
test("at a 20 px default font the navigation is reachable and the shell draws nothing over the page just under and at md and xl: 959, 960, 1599 and 1600 px", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    const cdp = await context.newCDPSession(page);
    for (const width of [
      MD * LARGE_FONT - 1,
      MD * LARGE_FONT,
      XL * LARGE_FONT - 1,
      XL * LARGE_FONT,
    ]) {
      const { at, main } = await loadAtFont(page, cdp, LARGE_FONT, width);
      const firstRow = page.getByRole("heading", { exact: true, level: 1, name: "Inbox" });
      await expect(firstRow).toBeVisible();
      const menu = page.getByRole("button", { exact: true, name: "Open navigation" });
      const sidebar = page.getByRole("complementary", { exact: true, name: "Navigation" });
      const rail = page.getByRole("complementary", { exact: true, name: "Collapsed sidebar" });
      if (width < XL * LARGE_FONT) {
        await expect(menu, `${at}: the compact bar's Menu`).toBeInViewport({ ratio: 1 });
        await expect(sidebar, `${at}: the sidebar beside the compact bar`).toBeHidden();
        await expect(rail, `${at}: the rail beside the compact bar`).toBeHidden();
        const header = page.locator("header").filter({ has: menu });
        const bar = await edgesOf(header, "the compact bar");
        if (width < SPLIT_WIDTH) {
          await expect(main.locator("[data-inbox-phone-bar]").and(header)).toBeVisible();
          const content = main.getByRole("region", { name: "Inbox empty state" });
          await expect(content).toBeVisible();
          const empty = await edgesOf(content, "the Inbox's empty state");
          expect(bar.bottom, `${at}: the Inbox starts below its navigation`).toBeLessThanOrEqual(
            empty.top + 1
          );
        } else {
          expect(overlap(bar, await edgesOf(main, "main")), `${at}: the compact bar over main`).toBe(
            false
          );
          expect(
            overlap(bar, await edgesOf(firstRow, "the page's first row")),
            `${at}: the compact bar over the page's first row`
          ).toBe(false);
        }
        await menu.click();
        const drawer = page.getByRole("dialog", { name: "Navigation" });
        await expect(
          drawer
            .getByRole("navigation", { name: "Navigation" })
            .getByRole("link", { name: "Inbox" }),
          `${at}: the drawer's navigation`
        ).toBeInViewport();
      } else {
        await expect(sidebar, `${at}: the sidebar`).toBeVisible();
        await expect(menu, `${at}: the compact bar's Menu beside the sidebar`).toBeHidden();
        await expect(
          sidebar
            .getByRole("navigation", { name: "Navigation" })
            .getByRole("link", { name: "Inbox" }),
          `${at}: the sidebar's navigation`
        ).toBeInViewport();
        const side = await edgesOf(sidebar, "the sidebar");
        expect(overlap(side, await edgesOf(main, "main")), `${at}: the sidebar over main`).toBe(
          false
        );
        expect(
          overlap(side, await edgesOf(firstRow, "the page's first row")),
          `${at}: the sidebar over the page's first row`
        ).toBe(false);
      }
    }
  } finally {
    await context.close();
  }
});
