import { gotoIssue, viewportAt } from "./issue-page";
import { drawer, seedConversation } from "./issue-page-drawer";
import { nodeRow } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { test as dispatchTest, expect, type Page } from "./test";

const test = dispatchTest.extend({
  context: async ({ context, signedIn }, use) => {
    if (signedIn !== false) await withIssuePage(context, signedIn);
    await use(context);
  },
});

async function lateComments(page: Page): Promise<string[]> {
  const held: string[] = [];
  await page.route(/\/api\/v1\/(issues|artifacts)\/[^/]+\/comments/, async (route) => {
    if (route.request().method() === "GET") {
      held.push(new URL(route.request().url()).pathname);
      await new Promise((resolve) => setTimeout(resolve, 1_500));
    }
    await route.fallback();
  });
  return held;
}

async function activeName(page: Page): Promise<string> {
  return page.evaluate(() => {
    const a = document.activeElement;
    if (a === null) return "null";
    return `${a.tagName}[${a.getAttribute("data-testid") ?? ""}|${a.getAttribute("data-node-id") ?? ""}|${(a.textContent ?? "").trim().slice(0, 20)}]`;
  });
}

for (const way of ["programmatic focus", "a key first", "the drawer first"] as const) {
  test(`probe3: a late landing at 1024 px after ${way}`, async ({ page }) => {
    const scene = await seedConversation();
    const held = await lateComments(page);
    await page.setViewportSize(viewportAt(1024));
    await gotoIssue(page, scene.path);
    if (way === "the drawer first") await expect(drawer(page)).toBeVisible();
    const row = nodeRow(page, scene.row).first();
    if (way === "a key first") await page.keyboard.press("Shift");
    await row.focus();
    const right = await activeName(page);
    await page.waitForTimeout(3_000);
    const later = await activeName(page);
    const shown = await drawer(page).isVisible();
    console.log(
      `PROBE3 ${way}: held=${held.length} after focus=${right} 3 s later=${later} drawer=${shown}`
    );
    expect(held.length, "no comments read was held").toBeGreaterThan(0);
    await expect(row).toBeFocused({ timeout: 1_000 });
  });
}
