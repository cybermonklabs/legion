import { expect, type Page, test } from "@playwright/test";
import {
  expectedRoles,
  expectOwnTouchTargets,
  openPage,
  SCHEMES,
  seriousAxeFindings,
} from "./rows";

const open = (page: Page, width: number, scheme: (typeof SCHEMES)[number] = "light") =>
  openPage(page, { hash: "segmented", heading: "Segmented controls", scheme, width });

for (const scheme of SCHEMES) {
  test(`the segmented page has no serious or critical axe finding in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1440, scheme);
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}

test("a part shows the shared focus outline and is chosen by keyboard", async ({ page }) => {
  await open(page, 1440);
  const group = page.getByRole("group", { name: "Layout, compact" });
  await group.getByRole("button", { name: "Table" }).focus();
  await page.keyboard.press("Tab");
  const board = group.getByRole("button", { name: "Board" });
  await expect(board).toBeFocused();
  const outline = await board.evaluate((node) => {
    const { outlineColor, outlineOffset, outlineStyle, outlineWidth } = getComputedStyle(node);
    return [outlineStyle, outlineWidth, outlineOffset, outlineColor];
  });
  const focus = (await expectedRoles(page, "light"))["focus"];
  expect(outline).toEqual(["solid", "2px", "2px", focus]);
  await page.keyboard.press("Enter");
  await expect(board).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByRole("status")).toHaveText("Chosen: board, all");
});

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  for (const width of [1440, 390]) {
    test(`each part keeps a 44 px target of its own at ${width} px`, async ({ page }) => {
      await open(page, width);
      await expectOwnTouchTargets(page, 21);
    });
  }
});
