import { expect, type Page, test } from "@playwright/test";
import {
  expectedRoles,
  expectOwnTouchTargets,
  openPage,
  SCHEMES,
  seriousAxeFindings,
} from "./rows";

const open = (page: Page, width: number, scheme: (typeof SCHEMES)[number] = "light") =>
  openPage(page, { hash: "toolbar", heading: "Toolbar buttons", scheme, width });

for (const scheme of SCHEMES) {
  test(`the toolbar page has no serious or critical axe finding in ${scheme}`, async ({ page }) => {
    await open(page, 1440, scheme);
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}

test("a toolbar button shows the shared focus outline and runs its press by keyboard", async ({
  page,
}) => {
  await open(page, 1440);
  const compact = page.getByRole("region", { name: "compact" });
  const button = compact.getByRole("button", { name: "Filter, folded · 2" });
  await button.focus();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Tab");
  await expect(button).toBeFocused();
  const outline = await button.evaluate((node) => {
    const { outlineColor, outlineOffset, outlineStyle, outlineWidth } = getComputedStyle(node);
    return [outlineStyle, outlineWidth, outlineOffset, outlineColor];
  });
  const focus = (await expectedRoles(page, "light"))["focus"];
  expect(outline).toEqual(["solid", "2px", "2px", focus]);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("status")).toHaveText("Presses: 1");
});

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  for (const width of [1440, 390]) {
    test(`each toolbar button keeps a 44 px target of its own at ${width} px`, async ({ page }) => {
      await open(page, width);
      await expectOwnTouchTargets(page, 36);
    });
  }
});
