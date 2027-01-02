import { createAsk, createIssue, createProject } from "./api";
import { pressFaults } from "./design-audits";
import { nextFrames } from "./frames";
import { contentsPane, gotoIssue, outlineControl, outlineSheet, phase } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { assertNoSidewaysScroll } from "./unclipped";
import { asUser } from "./users";

// SLOW(>=2s): seed an issue whose Contents tree scrolls, then drive all three viewport sizes.
test("Contents stays within the visible body and reaches its last entry", async ({
  browser,
}, info) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "Window allocation" });
      for (let index = 1; index <= 48; index++) {
        await createAsk(issue.key, { question: `Which mirror verifies rollout window ${index}?` });
      }
      return issue;
    },
    async (page, issue) => {
      for (const size of [
        { height: 768, width: 1023 },
        { height: 768, width: 1024 },
        { height: 820, width: 1180 },
      ]) {
        await test.step(`${size.width} × ${size.height}`, async () => {
          await page.setViewportSize(size);
          await gotoIssue(page, `/issues/${issue.key}/conversation`);
          const pane = contentsPane(page);
          const trigger = outlineControl(page);
          const sheet = outlineSheet(page);
          const split = size.width >= 1024;
          if (split) {
            await expect(pane).toBeVisible();
            await expect(trigger).toHaveCount(0);
          } else {
            await expect(pane).toHaveCount(0);
            await trigger.click();
            await expect(sheet).toBeVisible();
          }
          const host = split ? pane : sheet;
          const tree = host.getByRole("tree", { name: "Contents" });
          const entries = tree.getByRole("treeitem");
          await expect(entries).toHaveCount(48);
          await nextFrames(page);
          const box = await host.boundingBox();
          if (box === null) throw new Error("Contents has no visible box");
          const scroll = await tree.evaluate((node) => ({
            client: node.clientHeight,
            height: node.scrollHeight,
          }));
          const readingWidth = await page.getByTestId("issue-column").evaluate((column) => {
            const style = getComputedStyle(column);
            return (
              column.clientWidth -
              Number.parseFloat(style.paddingLeft) -
              Number.parseFloat(style.paddingRight)
            );
          });
          console.log(`CONTENTS_LAYOUT ${JSON.stringify({ ...size, box, readingWidth, scroll })}`);
          await page.screenshot({
            animations: "disabled",
            path: info.outputPath(`${size.width}-contents.png`),
          });
          expect(Math.round(box.y + box.height), "visible Contents ends at the viewport foot").toBe(
            size.height
          );
          if (split) {
            expect(box.width).toBe(Math.max(280, Math.round(size.width / 4)));
            expect(readingWidth).toBeGreaterThanOrEqual(600);
          } else {
            expect(box.width).toBe(size.width);
            expect(box.height).toBeGreaterThan(size.height - 64);
          }
          expect(scroll.client).toBeGreaterThanOrEqual(384);
          expect(scroll.height).toBeGreaterThan(scroll.client);
          const last = entries.last();
          const id = await last.getAttribute("data-contents-entry");
          if (id === null) throw new Error("The last Contents entry has no target");
          await last.scrollIntoViewIfNeeded();
          expect(await tree.evaluate((node) => node.scrollTop)).toBeGreaterThan(0);
          await last.click();
          const target = page.locator(`[data-node-row][data-node-id="${id}"]`);
          await expect(target).toBeFocused();
          await expect(target).toBeInViewport();
          if (!split) await expect(sheet).toHaveCount(0);
        });
      }
    }
  );
});

// SLOW(>=2s): one seeded issue, then the sheet opened at four sizes by touch.
// If this test fails because it is brittle, delete it.
test("by touch a press above the Outline sheet closes it, and its Close is whole and has a press area of its own", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Window allocation" });
  await createAsk(issue.key, { question: "Which mirror verifies the rollout window?" });
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    for (const { font, height, width } of [
      { font: 16, height: 768, width: 1023 },
      { font: 16, height: 1180, width: 820 },
      { font: 16, height: 844, width: 390 },
      { font: 32, height: 844, width: 280 },
    ]) {
      await test.step(`${width} px, ${font} px font`, async () => {
        await page.setViewportSize({ height, width });
        await gotoIssue(page, `/issues/${issue.key}/conversation`);
        await page.addStyleTag({ content: `html { font-size: ${font}px !important; }` });
        const outline = outlineControl(page);
        await outline.tap();
        const sheet = outlineSheet(page);
        const close = sheet.getByRole("button", { exact: true, name: "Close" });
        await expect(close).toBeFocused();
        const entry = sheet.getByRole("treeitem").first();
        await expect(entry).toBeVisible();
        await expect(close, "Close is cut").toBeInViewport({ ratio: 1 });
        await assertNoSidewaysScroll(sheet, "the sheet");
        if (font === 16) {
          expect
            .soft(
              await pressFaults(
                close,
                '[data-testid="issue-outline-sheet"] :is(button, a, [role="treeitem"])'
              ),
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
