import { createIssue, createProject } from "./api";
import { nextFrames } from "./frames";
import { gotoIssue, viewportAt } from "./issue-page";
import { drawer } from "./issue-page-drawer";
import { withIssuePage } from "./issue-page-option";
import { test as dispatchTest, expect } from "./test";

const test = dispatchTest.extend({
  context: async ({ context, signedIn }, use) => {
    if (signedIn !== false) await withIssuePage(context, signedIn);
    await use(context);
  },
});

for (const width of [1024, 390] as const) {
  test(`escape probe at ${width} px`, async ({ page }) => {
    await createProject({ key: "ESC", name: "Escape" });
    const { key } = await createIssue({ project: "ESC", title: "Nothing said yet" });
    const rowWords = page.getByRole("textbox", { exact: true, name: "Row words" });
    const where = () =>
      page.evaluate(() => {
        const at = document.activeElement;
        if (at === null) return "null";
        const bits = [at.tagName.toLowerCase()];
        for (const name of ["data-testid", "role", "aria-label", "data-tree-row", "data-tree-blank", "data-tree-line"]) {
          const value = at.getAttribute(name);
          if (value !== null) bits.push(`${name}=${value.slice(0, 50)}`);
        }
        return bits.join(" ");
      });
    for (const order of ["M then Escape", "Escape alone"] as const) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${key}/conversation?conversation=tree`);
      await expect(rowWords).toBeFocused();
      if (order === "M then Escape") await page.keyboard.press("Shift+M");
      const typed = await rowWords.inputValue().catch(() => "gone");
      await page.keyboard.press("Escape");
      await nextFrames(page);
      await page.waitForTimeout(500);
      const afterEscape = await where();
      const rows = await page.locator("[data-tree-row]").allInnerTexts();
      await page.keyboard.press("Shift+M");
      await nextFrames(page);
      await page.waitForTimeout(500);
      const opened = await drawer(page).isVisible();
      const afterPress = await where();
      let secondEscape = "";
      let opened2 = false;
      if (!opened) {
        await page.keyboard.press("Escape");
        await nextFrames(page);
        secondEscape = await where();
        await page.keyboard.press("Shift+M");
        await nextFrames(page);
        await page.waitForTimeout(500);
        opened2 = await drawer(page).isVisible();
      }
      console.log(
        `ESCAPE PROBE width=${width} order=${order} typed=${JSON.stringify(typed)} afterEscape=[${afterEscape}] rows=${JSON.stringify(rows).slice(0, 200)} shiftMOpened=${opened} afterPress=[${afterPress}] secondEscape=[${secondEscape}] openedAfterSecondEscape=${opened2}`
      );
    }
  });
}
