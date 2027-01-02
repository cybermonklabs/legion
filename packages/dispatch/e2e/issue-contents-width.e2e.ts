/** @stack real the posts that Contents lists are written through the API, and the page draws them from
 *  the tree that the server answers */

import type { Locator, Page } from "@playwright/test";

import { createIssue, createProject } from "./api";
import { pressFaults } from "./design-audits";
import { nextFrames } from "./frames";
import { closeDetails, detailsControl, marginShell, phase } from "./issue-page";
import { expect, test } from "./test";
import { comment } from "./tree-arrivals";
import { assertNoSidewaysScroll } from "./unclipped";
import { asUser } from "./users";

const POSTS = 48;

async function seedPosts(): Promise<{ readonly key: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "Window allocation" });
  for (let index = 1; index <= POSTS; index++) {
    await comment(key, `dispatch://${key}`, `Rollout window ${index} is open.`, false);
  }
  return { key };
}

function partsOf(page: Page) {
  const tab = page.getByTestId("tree-tab");
  return {
    outline: page.getByTestId("issue-tabs").getByRole("button", { exact: true, name: "Outline" }),
    pane: tab.locator("aside"),
    sheet: page.getByRole("dialog", { name: "Contents" }),
    tree: tab.locator('[role="tree"]'),
  };
}

function widthOf(pane: Locator): Promise<number> {
  return pane.evaluate((element) => Math.round(element.getBoundingClientRect().width));
}

async function openPosts(page: Page, key: string, details: "open" | "shut"): Promise<void> {
  await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
  await expect(partsOf(page).tree.locator("[data-tree-row]")).toHaveCount(POSTS);
  if (details === "shut") await closeDetails(page);
  else if (!(await marginShell(page).isVisible())) await detailsControl(page).click();
  await expect(marginShell(page)).toBeVisible({ visible: details === "open" });
}

// SLOW(>=2s): seed an issue whose Contents list scrolls, then drive all four viewport sizes.
test("Contents stays within the visible body and reaches its last entry", async ({
  browser,
}, info) => {
  await phase(browser, seedPosts, async (page, { key }) => {
    const { outline, pane, sheet, tree } = partsOf(page);
    for (const size of [
      { height: 768, width: 1023 },
      { height: 768, width: 1024 },
      { height: 820, width: 1180 },
      { height: 1080, width: 1920 },
    ]) {
      await test.step(`${size.width} × ${size.height}`, async () => {
        await page.setViewportSize(size);
        await openPosts(page, key, "shut");
        const split = size.width >= 1024;
        if (split) {
          await expect(pane).toBeVisible();
          await expect(outline).toHaveCount(0);
          // Away from both ends of the page, where Contents stands still beside the rows.
          await page.evaluate(() => window.scrollTo(0, 300));
        } else {
          await expect(pane).toBeHidden();
          await outline.click();
          await expect(sheet).toBeVisible();
        }
        const host = split ? pane.locator("[data-tree-map-pane]") : sheet;
        const entries = host.getByRole("link");
        await expect(entries).toHaveCount(POSTS);
        await nextFrames(page);
        const box = await host.boundingBox();
        if (box === null) throw new Error("Contents has no visible box");
        await page.screenshot({
          animations: "disabled",
          path: info.outputPath(`${size.width}-contents.png`),
        });
        expect(Math.round(box.y + box.height), "visible Contents ends at the viewport foot").toBe(
          size.height
        );
        if (split) {
          const wide = Math.min(420, Math.max(280, Math.round(size.width / 4)));
          expect(await widthOf(pane)).toBe(wide);
          expect(await tree.evaluate((element) => element.clientWidth)).toBeGreaterThanOrEqual(600);
        } else {
          expect(box.width).toBe(size.width);
        }

        const last = entries.last();
        await expect(last).not.toBeInViewport();
        await last.scrollIntoViewIfNeeded();
        await last.click();
        const target = tree.locator("[data-tree-row]").filter({ hasText: `window ${POSTS} is` });
        await expect(target).toBeFocused();
        await expect(target).toBeInViewport();
        if (!split) await expect(sheet).toHaveCount(0);
      });
    }
  });
});

// SLOW(>=2s): two loads with Details open beside the conversation.
test("with Details open beside the conversation Contents takes a quarter of what is left, and gives its place to the fold-out above the rows where they would have less than 600 px", async ({
  browser,
}) => {
  await phase(browser, seedPosts, async (page, { key }) => {
    const { outline, pane, tree } = partsOf(page);
    const foldOut = page.getByTestId("tree-tab").getByRole("button", { name: "Contents" });
    await page.setViewportSize({ height: 900, width: 1440 });
    await openPosts(page, key, "open");
    await expect(pane).toBeVisible();
    await expect(foldOut).toBeHidden();
    expect(await widthOf(pane)).toBe(280);
    expect(await tree.evaluate((element) => element.clientWidth)).toBeGreaterThanOrEqual(600);

    await page.setViewportSize({ height: 900, width: 1280 });
    await expect(pane).toBeHidden();
    await expect(outline).toHaveCount(0);
    await expect(foldOut).toBeVisible();
    expect(await tree.evaluate((element) => element.clientWidth)).toBeGreaterThanOrEqual(600);
    await closeDetails(page);
    await expect(pane).toBeVisible();
    await expect(foldOut).toBeHidden();
  });
});

// SLOW(>=2s): one seeded issue, then the sheet opened at four sizes by touch.
// If this test fails because it is brittle, delete it.
test("by touch a press above the Outline sheet closes it, and its Close is whole and has a press area of its own", async ({
  browser,
}) => {
  const { key } = await seedPosts();
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    const { outline, sheet } = partsOf(page);
    const close = sheet.getByRole("button", { exact: true, name: "Close" });
    for (const { font, height, width } of [
      { font: 16, height: 768, width: 1023 },
      { font: 16, height: 1180, width: 820 },
      { font: 16, height: 844, width: 390 },
      { font: 32, height: 844, width: 280 },
    ]) {
      await test.step(`${width} px, ${font} px font`, async () => {
        await page.setViewportSize({ height, width });
        await openPosts(page, key, "shut");
        await page.addStyleTag({ content: `html { font-size: ${font}px !important; }` });
        await outline.tap();
        await expect(close).toBeFocused();
        await expect(sheet.getByRole("link").first()).toBeVisible();
        await expect(close, "Close is cut").toBeInViewport({ ratio: 1 });
        await assertNoSidewaysScroll(sheet, "the sheet");
        if (font === 16) {
          expect
            .soft(
              await pressFaults(close, '[data-testid="issue-outline-sheet"] :is(button, a)'),
              "the press area of Close"
            )
            .toEqual([]);
        } else {
          const face = await close.boundingBox();
          expect.soft(face?.height, "the height of Close").toBeGreaterThanOrEqual(44);
          expect.soft(face?.width, "the width of Close").toBeGreaterThanOrEqual(44);
        }
        const top = (await sheet.boundingBox())?.y ?? 0;
        await page.touchscreen.tap(width / 2, top / 2);
        await expect(sheet, "a press above the sheet left it open").toHaveCount(0);
        await expect(outline, "the closed sheet left the focus off Outline").toBeFocused();
      });
    }
  } finally {
    await context.close();
  }
});
