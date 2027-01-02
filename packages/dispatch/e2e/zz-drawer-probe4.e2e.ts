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
      held.push("landed");
    }
    await route.fallback();
  });
  return held;
}

async function pressAndWatch(page: Page, way: "mouse" | "touch"): Promise<void> {
  const scene = await seedConversation();
  const held = await lateComments(page);
  await page.setViewportSize(viewportAt(1024));
  await gotoIssue(page, scene.path);
  const row = nodeRow(page, scene.row).first();
  await expect(row).toBeVisible();
  const box = await row.boundingBox();
  if (box === null) throw new Error("the row has no box");
  const x = box.x + Math.min(box.width - 4, 120);
  const y = box.y + box.height / 2;
  if (way === "mouse") await page.mouse.click(x, y);
  else await page.touchscreen.tap(x, y);
  const stillOut = held.length > 0 && !held.includes("landed");
  await page.waitForTimeout(3_000);
  const inRow = await row.evaluate((element) => element.contains(document.activeElement));
  const active = await page.evaluate(() => {
    const a = document.activeElement;
    return a === null ? "null" : `${a.tagName}[${a.getAttribute("data-testid") ?? ""}]`;
  });
  const shown = await drawer(page).isVisible();
  console.log(
    `PROBE4 ${way}: comments read still out at the press=${stillOut} focus in row=${inRow} active=${active} drawer open=${shown}`
  );
  expect(stillOut, "the comments read had landed before the press").toBe(true);
  expect(shown, `after a ${way} press the later opening still opened Details`).toBe(false);
}

test("probe4: a mouse press on the row ends the late opening at 1024 px", async ({ page }) => {
  await pressAndWatch(page, "mouse");
});

test.describe("by touch", () => {
  test.use({ hasTouch: true });
  test("probe4: a touch on the row ends the late opening at 1024 px", async ({ page }) => {
    await pressAndWatch(page, "touch");
  });
});
