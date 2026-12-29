import { expect, type Page, test } from "@playwright/test";
import {
  expectedRoles,
  expectOwnTouchTargets,
  openPage,
  SCHEMES,
  seriousAxeFindings,
} from "./rows";

const open = (page: Page, width: number, scheme: (typeof SCHEMES)[number] = "light") =>
  openPage(page, { hash: "toggles", heading: "Icon toggles", scheme, width });

for (const scheme of SCHEMES) {
  test(`the icon toggles page has no serious or critical axe finding in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1440, scheme);
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}

test("an icon toggle shows the shared focus outline and is pressed by keyboard", async ({
  page,
}) => {
  await open(page, 1440);
  const standard = page.getByRole("region", { name: "standard" });
  const pin = standard.getByRole("button", { exact: true, name: "Pin" });
  await standard.getByRole("button", { exact: true, name: "Unpin another" }).focus();
  await page.keyboard.press("Shift+Tab");
  await expect(pin).toBeFocused();
  const outline = await pin.evaluate((node) => {
    const { outlineColor, outlineOffset, outlineStyle, outlineWidth } = getComputedStyle(node);
    return [outlineStyle, outlineWidth, outlineOffset, outlineColor];
  });
  const roles = await expectedRoles(page, "light");
  expect(outline).toEqual(["solid", "2px", "2px", roles["focus"]]);
  await page.keyboard.press("Space");
  const unpin = standard.getByRole("button", { exact: true, name: "Unpin" });
  await expect(unpin).toBeFocused();
  await expect(unpin).toHaveCSS("background-color", String(roles["primary"]));
  await expect(page.getByRole("status")).toHaveText("Pinned: standard");
});

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  for (const width of [1440, 390]) {
    test(`each icon toggle keeps a 44 px target of its own at ${width} px`, async ({ page }) => {
      await open(page, width);
      await expectOwnTouchTargets(page, 8);
    });
  }
});
