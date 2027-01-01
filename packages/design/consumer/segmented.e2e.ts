import { expect, type Page, test } from "@playwright/test";
import {
  expectChosenByItsEdge,
  expectedRoles,
  expectHeldEnterPressesOnce,
  expectOwnTouchTargets,
  forceColours,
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

for (const scheme of SCHEMES) {
  test(`the outline of a focused part is drawn whole beside the chosen part in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1440, scheme);
    const group = page.getByRole("group", { exact: true, name: "Section, compact" });
    await group.getByRole("button", { name: /^Blocked on you/ }).press("Enter");
    await page.keyboard.press("Shift+Tab");
    const all = group.getByRole("button", { name: "All" });
    await expect(all).toBeFocused();
    const box = await all.boundingBox();
    if (box === null) throw new Error("the part is not drawn");
    const x = Math.floor(box.x - 4);
    const width = Math.ceil(box.x + box.width + 4) - x;
    const clip = { height: 4, width, x, y: Math.round(box.y + box.height / 2 - 2) };
    const png = await page.screenshot({ animations: "disabled", clip, scale: "css" });
    const colours = await page.evaluate(async (data) => {
      const image = new Image();
      image.src = `data:image/png;base64,${data}`;
      await image.decode();
      const canvas = document.createElement("canvas");
      const context = canvas.getContext("2d");
      if (context === null) throw new Error("no canvas to read the screenshot");
      canvas.width = image.width;
      canvas.height = image.height;
      context.drawImage(image, 0, 0);
      return Array.from({ length: image.width }, (_, x) =>
        [...context.getImageData(x, 2, 1, 1).data].join(" ")
      );
    }, png.toString("base64"));
    const outline = colours[1];
    expect(colours.slice(4, -8), "UNKNOWN: no outline in the screenshot").not.toContain(outline);
    expect(colours.slice(-5)).toContain(outline);
  });
}

test("Enter held on a part presses it once", async ({ page }) => {
  await open(page, 1440);
  const group = page.getByRole("group", { name: "Layout, compact" });
  await expectHeldEnterPressesOnce(page, group.getByRole("button", { name: "Board" }));
});

test("the chosen part stands out from the others under forced colours", async ({ page }) => {
  await open(page, 1440);
  await forceColours(page);
  const group = page.getByRole("group", { exact: true, name: "Section, compact" });
  const all = group.getByRole("button", { name: "All" });
  const blocked = group.getByRole("button", { name: /^Blocked on you/ });
  await expectChosenByItsEdge(all, blocked);
  await blocked.click();
  await expectChosenByItsEdge(blocked, all);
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
