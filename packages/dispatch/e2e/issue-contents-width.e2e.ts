import { createAsk, createIssue, createProject } from "./api";
import { nextFrames } from "./frames";
import { contentsPane, gotoIssue, outlineControl, outlineSheet, phase } from "./issue-page";
import { expect, test } from "./test";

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
