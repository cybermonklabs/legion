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
  openPage(page, { hash: "chips", heading: "Chips", scheme, width });

for (const scheme of SCHEMES) {
  test(`the chips page has no serious or critical axe finding in ${scheme}`, async ({ page }) => {
    await open(page, 1440, scheme);
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}

test("a chip shows the shared focus outline and is chosen by keyboard", async ({ page }) => {
  await open(page, 1440);
  const chip = page.getByRole("region", { name: "compact" }).getByRole("button", {
    name: "Choose muted",
  });
  await chip.focus();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Tab");
  await expect(chip).toBeFocused();
  const outline = await chip.evaluate((node) => {
    const { outlineColor, outlineOffset, outlineStyle, outlineWidth } = getComputedStyle(node);
    return [outlineStyle, outlineWidth, outlineOffset, outlineColor];
  });
  const focus = (await expectedRoles(page, "light"))["focus"];
  expect(outline).toEqual(["solid", "2px", "2px", focus]);
  await expect(chip).toHaveAttribute("aria-pressed", "false");
  await page.keyboard.press("Space");
  await expect(chip).toHaveAttribute("aria-pressed", "true");
});

test("a chip too long for its room cuts its words and keeps its mark", async ({ page }) => {
  await open(page, 1440);
  const chip = page.getByRole("region", { name: "compact" }).getByRole("button", {
    name: "Project: a name too long for the room",
  });
  const drawn = await chip.evaluate((node) => {
    const words = node.querySelector("[title]");
    const mark = node.querySelector("[aria-hidden]")?.getBoundingClientRect();
    const face = node.getBoundingClientRect();
    return {
      cut: words !== null && words.scrollWidth > words.clientWidth,
      inRoom: face.width <= (node.parentElement?.clientWidth ?? 0),
      markInside: mark !== undefined && mark.width > 0 && mark.right <= face.right,
    };
  });
  expect(drawn).toEqual({ cut: true, inRoom: true, markInside: true });
});

test("a chip of a field shows every word of its value, on more lines when one is too short", async ({
  page,
}) => {
  await open(page, 1440);
  const chip = page.getByRole("region", { name: "compact" }).getByRole("button", {
    name: "Owner a value too long for one line of the room",
  });
  const drawn = await chip.evaluate((node) => {
    const face = node.getBoundingClientRect();
    const words = [...node.children].map((part) => part.getBoundingClientRect());
    return {
      cut: [node, ...node.children].some((part) => part.scrollWidth > part.clientWidth + 1),
      inRoom: face.width <= (node.parentElement?.clientWidth ?? 0),
      lines: (words[1]?.height ?? 0) > 1.5 * (words[0]?.height ?? 0),
      wordsInside: words.every((word) => word.top >= face.top && word.bottom <= face.bottom),
    };
  });
  expect(drawn).toEqual({ cut: false, inRoom: true, lines: true, wordsInside: true });
});

test("a chip in a disabled group does not look as if it can be pressed", async ({ page }) => {
  await open(page, 1440);
  const underThePointer = async (name: string) => {
    const chip = page.getByRole("button", { exact: true, name }).first();
    const border = () => chip.evaluate((node) => getComputedStyle(node).borderTopColor);
    const rest = await border();
    await chip.hover();
    return {
      cursor: await chip.evaluate((node) => getComputedStyle(node).cursor),
      lights: (await border()) !== rest,
    };
  };
  expect(await underThePointer("No choice")).toEqual({ cursor: "pointer", lights: true });
  expect(await underThePointer("Off")).toEqual({ cursor: "default", lights: false });
});

test("Enter held on a chip presses it once", async ({ page }) => {
  await open(page, 1440);
  await expectHeldEnterPressesOnce(page, page.getByRole("button", { name: "No choice" }).first());
  await expect(page.getByRole("status")).toHaveText("Presses: 2");
});

test("a chosen chip stands out from the others under forced colours", async ({ page }) => {
  await open(page, 1440);
  await forceColours(page);
  const compact = page.getByRole("region", { name: "compact" });
  const held = compact.getByRole("button", { exact: true, name: "Held" });
  for (const tone of ["neutral", "muted", "danger"]) {
    const chip = compact.getByRole("button", { name: `Choose ${tone}` });
    await chip.click();
    await expectChosenByItsEdge(chip, held);
    await page.mouse.move(0, 0);
    await expectChosenByItsEdge(chip, held);
  }
});

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  for (const width of [1440, 390]) {
    test(`each chip keeps a 44 px target of its own at ${width} px`, async ({ page }) => {
      await open(page, width);
      await expectOwnTouchTargets(page, 34);
    });
  }
});
