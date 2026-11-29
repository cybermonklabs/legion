/**
 * The shell's resize row reads a whole page load of a real issue, whose shell and review margin
 * are drawn from what the server answers for that issue, which a recording does not replay. It
 * reads that load on every frame of two resizes across 1280 px.
 */
import { expect, type Page, test } from "@playwright/test";

import { createIssue, createProject } from "./api";
import { nextFrames } from "./frames";
import { resetDatabase } from "./seed";
import { asUser } from "./users";

test.beforeEach(async () => {
  await resetDatabase();
});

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

// dispatch://INFRA-1630. The shell and the margin decided the 1280 px breakpoint on two clocks:
// the shell's `xl:flex` is CSS, which the browser applies in the frame the window crosses, and
// the margin's place was React state from `useMediaQuery`, which renders a task or two later.
// Crossing upward, the margin's wrapper was still `display: contents` in that gap, so its sheet
// was a full-width flex child of the desktop shell: `<main>` fell to almost nothing and the margin
// ran past the viewport for one or two frames, 16 to 39 ms. A reading of the settled page never
// sees that, so this row records every animation frame, from before the first resize to after
// the page settled from the last, and holds each one to the layout the page settles at for that
// frame's width: `<main>` as wide, the margin's box where it settles and inside the viewport, and
// nothing wider than the viewport.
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
