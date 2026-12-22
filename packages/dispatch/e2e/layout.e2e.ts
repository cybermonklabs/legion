/** @stack real
 * The shell's resize row reads a whole page load of a real issue, whose shell and review margin
 * are drawn from what the server answers for that issue, which a recording does not replay. It
 * reads that load on every frame of two resizes across 1280 px.
 */
import { createAsk, createIssue, createProject } from "./api";
import { nextFrames } from "./frames";
import { type CDPSession, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/** What one animation frame laid out, as the resize row below reads it. */
interface ResizeFrame {
  innerWidth: number;
  /** `<main>`'s width. */
  main: number;
  /** The margin's own box, the sheet the compact layout lays over the page or the column the
   *  desktop one lays beside it; null in a frame that draws no margin at all. */
  margin: { left: number; right: number; width: number } | null;
  scrollWidth: number;
}

declare global {
  interface Window {
    /** The resize row's reading of the page as it is laid out at this moment. */
    __readResizeFrame?: () => ResizeFrame;
    /** Every animation frame the resize row has recorded, while `__resizeRecording` holds. */
    __resizeFrames?: ResizeFrame[];
    __resizeRecording?: boolean;
  }
}

/** Waits until the page shows the layout `side` of 1280 px draws, by the controls only that
 *  layout's render puts there, and then two frames more, so what is read next is the settled
 *  page rather than the frame the render landed in. */
async function settledAt(page: Page, side: "compact" | "desktop"): Promise<void> {
  if (side === "desktop") {
    await expect(
      page.getByRole("complementary", { exact: true, name: "Review margin" })
    ).toBeVisible();
    await expect(
      page.getByRole("complementary", { exact: true, name: "Navigation" })
    ).toBeVisible();
  } else {
    await expect(page.getByRole("button", { name: /^Open review panel/ })).toBeVisible();
    await expect(page.getByRole("button", { exact: true, name: "Open navigation" })).toBeVisible();
  }
  await nextFrames(page);
}

// The browser applies the shell's `xl:` classes in the frame the window crosses 1280 px, and
// `isCompactViewport` follows a task or two later, so a frame or two can draw a layout the page
// never settles at, which a reading of the settled page never sees. So this row records every
// animation frame, from before the first resize to after the page settled from the last, and
// holds each one to the layout the page settles at for that frame's width: `<main>` as wide, the
// margin's box where it settles and inside the viewport, and nothing wider than the viewport.
// SLOW(>=2s): a whole page load, then two resizes, each read on every frame until it settles.
test("the resize row that crosses 1280 px in both directions and reads every animation frame: no frame draws the compact margin inside the desktop shell, and main keeps its width", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Review this issue.",
    title: "A margin route",
  });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(`/issues/${issue.key}`);
    await settledAt(page, "desktop");
    await page.evaluate(() => {
      window.__readResizeFrame = () => {
        const main = document.querySelector('[data-testid="main-content"]');
        const sheet = document
          .querySelector('[data-testid="margin-sheet"]')
          ?.getBoundingClientRect();
        return {
          innerWidth: window.innerWidth,
          main: main === null ? 0 : main.getBoundingClientRect().width,
          margin:
            sheet === undefined || sheet.width === 0
              ? null
              : { left: sheet.left, right: sheet.right, width: sheet.width },
          scrollWidth: document.documentElement.scrollWidth,
        };
      };
    });
    // The page as it settled, which `settledAt` has just waited for.
    const settledLayout = () =>
      page.evaluate(() => {
        const frame = window.__readResizeFrame?.();
        if (frame === undefined) throw new Error("the page's layout reading was not installed");
        return frame;
      });
    const desktop = await settledLayout();

    // From here to the end, one reading in every animation frame the page draws.
    await page.evaluate(() => {
      const frames: ResizeFrame[] = [];
      window.__resizeFrames = frames;
      window.__resizeRecording = true;
      const record = () => {
        const frame = window.__readResizeFrame?.();
        if (frame !== undefined) frames.push(frame);
        if (window.__resizeRecording) requestAnimationFrame(record);
      };
      requestAnimationFrame(record);
    });
    await page.setViewportSize({ height: 900, width: 1279 });
    await settledAt(page, "compact");
    const compact = await settledLayout();
    await page.setViewportSize({ height: 900, width: 1440 });
    await settledAt(page, "desktop");
    const frames = await page.evaluate(() => {
      window.__resizeRecording = false;
      return window.__resizeFrames ?? [];
    });

    expect(desktop.margin, "the settled desktop page draws its margin").not.toBeNull();
    expect(compact.margin, "the settled compact page draws its margin").not.toBeNull();
    // Every frame is at one of the two widths the row set, and both are read: a clause about
    // every frame is true of none at all.
    expect(frames.filter((frame) => frame.innerWidth === 1279).length).toBeGreaterThan(0);
    expect(frames.filter((frame) => frame.innerWidth === 1440).length).toBeGreaterThan(0);
    expect(
      frames.filter((frame) => frame.innerWidth !== 1279 && frame.innerWidth !== 1440)
    ).toEqual([]);
    const squeezed = frames
      .map((frame, index) => ({ frame, index }))
      .filter(({ frame }) => {
        const settled = frame.innerWidth === 1440 ? desktop : compact;
        return (
          frame.scrollWidth > frame.innerWidth ||
          Math.abs(frame.main - settled.main) > 1 ||
          frame.margin === null ||
          settled.margin === null ||
          frame.margin.left < 0 ||
          frame.margin.right > frame.innerWidth ||
          Math.abs(frame.margin.left - settled.margin.left) > 1 ||
          Math.abs(frame.margin.width - settled.margin.width) > 1
        );
      });
    expect(
      squeezed,
      `of ${frames.length} frames, these drew a layout other than the one the page settles at ` +
        `for their width (settled: ${JSON.stringify({ compact, desktop })}): the compact margin ` +
        "inside the desktop shell, or the desktop margin over the compact one"
    ).toEqual([]);
  } finally {
    await context.close();
  }
});

/**
 * Loads `url` afresh at `width` px with a `font` px default font, and waits until `<main>` is
 * drawn at that font: the page is drawn at the size the row says it reads, so a 16 px reading
 * cannot pass for this one. Chromium's `Page.setFontSizes` sets the reader's default font, so a
 * row that loads with it runs in Chromium. `at` names the load in the row's messages.
 */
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

// The shell's two halves read one breakpoint whatever the reader's default font size. The `xl:`
// classes that place the sidebar, its rail and the compact bar compile to
// `@media (width >= 80rem)`, and a media query's rem is the browser's default font size; the
// compact bar with its Menu is drawn while `COMPACT_VIEWPORT_QUERY` holds
// (`web/src/features/shell/useDialog.ts`). Were that query written in pixels, a reader at a
// 20 px default font would meet neither the sidebar nor the Menu from 1280 to 1599 px, and one at
// 12 px neither from 960 to 1279 px. This row reads, at those fonts inside those bands and at the
// browser's own 16 px either side of 1280 px, that the Menu, the rail or the sidebar is drawn, on
// a fresh load held to its font size each time (`loadAtFont`).
// SLOW(>=2s): five page loads, each at its own font size and width.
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
      // One read is safe: AppShell draws main and its navigation in one commit, after the font.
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

/** A reader's own larger default font size, at which every `rem` is 20 px. */
const LARGE_FONT = 20;
/** Tailwind's `md` and `xl` in rem (`--breakpoint-md`, `--breakpoint-xl` in its `theme.css`):
 *  from `xl` the shell draws its sidebar beside `<main>`, and under it the compact bar with its
 *  Menu; `md` is where the pages' own `md:` classes and `MD_VIEWPORT_QUERY` switch. */
const MD = 48;
const XL = 80;

/** A box the page draws, in the page's px. */
interface Edges {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

/** The box `locator` draws, which the row has already waited to see drawn. */
async function edgesOf(locator: Locator, what: string): Promise<Edges> {
  // One read is safe: each caller has already waited to see this box drawn.
  const box = await locator.boundingBox();
  if (box === null) throw new Error(`${what} is not drawn`);
  return { bottom: box.y + box.height, left: box.x, right: box.x + box.width, top: box.y };
}

/** Whether two boxes share more than the pixel two boxes laid side by side meet within. */
function overlap(a: Edges, b: Edges): boolean {
  return (
    Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 &&
    Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1
  );
}

async function expectNavigationDrawer(page: Page, menu: Locator, at: string): Promise<void> {
  await menu.click();
  const drawer = page.getByRole("dialog", { name: "Navigation" });
  await expect(
    drawer.getByRole("navigation", { name: "Navigation" }).getByRole("link", { name: "Inbox" }),
    `${at}: the drawer's navigation`
  ).toBeInViewport();
}

async function expectShellNavigation(
  page: Page,
  width: number,
  at: string,
  main: Locator,
  firstItem: Locator
): Promise<void> {
  const menu = page.getByRole("button", { exact: true, name: "Open navigation" });
  const sidebar = page.getByRole("complementary", { exact: true, name: "Navigation" });
  const rail = page.getByRole("complementary", { exact: true, name: "Collapsed sidebar" });
  if (width < XL * LARGE_FONT) {
    await expect(menu, `${at}: the compact bar's Menu`).toBeInViewport({ ratio: 1 });
    await expect(sidebar, `${at}: the sidebar beside the compact bar`).toBeHidden();
    await expect(rail, `${at}: the rail beside the compact bar`).toBeHidden();
    const bar = await edgesOf(page.locator("header").filter({ has: menu }), "the compact bar");
    expect(
      overlap(bar, await edgesOf(main, "main")),
      `${at}: the compact bar over main`
    ).toBe(false);
    expect(
      overlap(bar, await edgesOf(firstItem, "the page's first item")),
      `${at}: the compact bar over the page's first item`
    ).toBe(false);
    await expectNavigationDrawer(page, menu, at);
  } else {
    await expect(sidebar, `${at}: the sidebar`).toBeVisible();
    await expect(menu, `${at}: the compact bar's Menu beside the sidebar`).toBeHidden();
    await expect(
      sidebar.getByRole("navigation", { name: "Navigation" }).getByRole("link", { name: "Inbox" }),
      `${at}: the sidebar's navigation`
    ).toBeInViewport();
    const side = await edgesOf(sidebar, "the sidebar");
    expect(overlap(side, await edgesOf(main, "main")), `${at}: the sidebar over main`).toBe(false);
    expect(
      overlap(side, await edgesOf(firstItem, "the page's first item")),
      `${at}: the sidebar over the page's first item`
    ).toBe(false);
  }
}

// The row above reads widths inside each layout. This one reads a 20 px default font at the
// widths the shell's layouts switch at, where `xl` is 1600 px and `md` 960 px, one pixel under
// each and at it, with a fresh load at each. At each it holds the layout that side of `xl` draws,
// the navigation reachable in it - the sidebar beside `<main>`, or the Menu and the drawer it
// opens - and nothing the shell draws over the page: the sidebar clear of `<main>` and of the
// page's first row, the compact bar above both. Settings leaves this navigation to the shell.
// SLOW(>=2s): four Settings page loads at a 20 px default font, one at each width.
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

      // The Inbox owns the bar inside main. It must clear the list's first item, which may
      // be a band heading rather than an Inbox row.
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
