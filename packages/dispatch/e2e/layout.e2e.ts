/** @stack real Navigation and review controls remain reachable at non-default browser font sizes. */
import { type CDPSession, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

async function loadAtFont(
  page: Page,
  cdp: CDPSession,
  font: number,
  width: number,
  url = "/"
): Promise<{ at: string; main: Locator }> {
  const at = `at ${width} px with a ${font} px default font`;
  await cdp.send("Page.setFontSizes", { fontSizes: { fixed: 13, standard: font } });
  await page.setViewportSize({ height: 900, width });
  await page.goto(url);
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
      const { at, main } = await loadAtFont(page, cdp, LARGE_FONT, width, "/settings");
      const firstRow = main.getByRole("heading", { exact: true, level: 1, name: "Settings" });
      await expect(firstRow).toBeVisible();
      await expectShellNavigation(page, width, at, main, firstRow);
    }
  } finally {
    await context.close();
  }
});

test("at 959 and 960 px with a 20 px default font, the Inbox has one navigation menu above its list", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Inbox navigation" });
  await createAsk(
    issue.key,
    { question: "Which release should go first?" },
    { actor: { id: "e2e-layout", kind: "session" }, as: "agent" }
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const cdp = await context.newCDPSession(page);
    for (const width of [MD * LARGE_FONT - 1, MD * LARGE_FONT]) {
      const { at, main } = await loadAtFont(page, cdp, LARGE_FONT, width);
      const bar = main.locator("[data-inbox-phone-bar]");
      await expect(bar, `${at}: the Inbox phone bar`).toBeVisible();
      const menu = page.getByRole("button", { exact: true, name: "Open navigation" });
      await expect(menu, `${at}: only the Inbox offers a navigation menu`).toHaveCount(1);
      const inboxMenu = bar.getByRole("button", { exact: true, name: "Open navigation" });
      await expect(inboxMenu, `${at}: the Inbox menu`).toBeInViewport({ ratio: 1 });

      const firstItem = main.getByTestId("inbox-list").locator("li").first();
      await expect(firstItem, `${at}: the Inbox list's first item`).toBeInViewport();
      expect(
        (await edgesOf(bar, "the Inbox phone bar")).bottom,
        `${at}: the Inbox phone bar's bottom is above the list's first item`
      ).toBeLessThanOrEqual((await edgesOf(firstItem, "the Inbox list's first item")).top + 1);
      await expectNavigationDrawer(page, inboxMenu, at);
    }
    for (const width of [XL * LARGE_FONT - 1, XL * LARGE_FONT]) {
      const { at, main } = await loadAtFont(page, cdp, LARGE_FONT, width);
      await expect(main.locator("[data-inbox-phone-bar]")).toBeHidden();
      const firstItem = main.getByTestId("inbox-list").locator("li").first();
      await expect(firstItem, `${at}: the Inbox list's first item`).toBeInViewport();
      await expectShellNavigation(page, width, at, main, firstItem);
    }
  } finally {
    await context.close();
  }
});
