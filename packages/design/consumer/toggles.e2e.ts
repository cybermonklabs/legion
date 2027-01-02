import { expect, type Locator, type Page, test } from "@playwright/test";
import {
  expectedRoles,
  expectHeldEnterPressesOnce,
  expectOwnTouchTargets,
  forceColours,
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

test("Enter held on an icon toggle presses it once", async ({ page }) => {
  await open(page, 1440);
  const standard = page.getByRole("region", { name: "standard" });
  await expectHeldEnterPressesOnce(page, standard.getByRole("button").first());
});

test("a pressed icon toggle keeps its filled icon under forced colours", async ({
  browserName,
  page,
}) => {
  test.skip(
    browserName !== "chromium",
    "WebKit reports forced colours to the page and paints the author's colours"
  );
  await open(page, 1440);
  const paint = (button: Locator) =>
    button.evaluate((node) => {
      const icon = node.querySelector("svg");
      return {
        face: getComputedStyle(node).backgroundColor,
        fill: icon === null ? undefined : getComputedStyle(icon).fill,
      };
    });
  const primary = (await expectedRoles(page, "light"))["primary"];
  await forceColours(page);
  for (const look of ["standard", "quiet"]) {
    const toggle = page.getByRole("region", { name: look }).getByRole("button").first();
    expect((await paint(toggle)).fill).toBe("none");
    await toggle.click();
    await expect(toggle).toHaveAccessibleName("Unpin");
    const pressed = await paint(toggle);
    expect(pressed.face, "UNKNOWN: forced colours do not reach the page's paint").not.toBe(primary);
    expect(pressed.fill).toMatch(/^rgb/);
    expect(pressed.fill).not.toBe(pressed.face);
  }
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
