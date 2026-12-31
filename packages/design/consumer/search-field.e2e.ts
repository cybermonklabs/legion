import { expect, type Page, test } from "@playwright/test";
import { expectedRoles, openPage, pointers, SCHEMES, seriousAxeFindings } from "./rows";

const open = (page: Page, width: number, scheme: (typeof SCHEMES)[number] = "light") =>
  openPage(page, { hash: "search-field", heading: "Search fields", scheme, width });

for (const scheme of SCHEMES) {
  test(`the search field page has no serious or critical axe finding in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1440, scheme);
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}

test("a search field shows the shared focus outline and takes what is typed", async ({ page }) => {
  await open(page, 1440);
  const field = page.getByRole("searchbox", { name: "Author" });
  await field.focus();
  const drawn = await field.evaluate((node) => {
    const style = getComputedStyle(node);
    return [
      style.outlineStyle,
      style.outlineWidth,
      style.outlineOffset,
      style.outlineColor,
      style.borderTopColor,
    ];
  });
  const focus = (await expectedRoles(page, "light"))["focus"];
  expect(drawn).toEqual(["solid", "2px", "2px", focus, focus]);
  await page.keyboard.type("ada");
  await expect(page.getByRole("status")).toHaveText("Words: ada");
});

test("a search field fills its place, or takes the rest of a line", async ({ page }) => {
  await open(page, 1440);
  const [place, whole, rest, words] = await Promise.all([
    page.getByRole("status").boundingBox(),
    page.getByRole("searchbox", { name: "Empty" }).boundingBox(),
    page.getByRole("searchbox", { name: "Filter shortcuts" }).boundingBox(),
    page.getByText("Shortcuts", { exact: true }).boundingBox(),
  ]);
  if (place === null || whole === null || rest === null || words === null) {
    throw new Error("UNKNOWN: a part of the page is not drawn");
  }
  expect(whole.width).toBeCloseTo(place.width, 1);
  expect(rest.x + rest.width).toBeCloseTo(place.x + place.width, 1);
  expect(rest.x).toBeCloseTo(words.x + words.width + 16, 1);
});

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  test("a search field is 44 px high on a wide and a narrow screen", async ({ page }) => {
    await open(page, 1440);
    const { anyCoarse } = await pointers(page);
    expect(anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
    const heights = () =>
      page
        .getByRole("searchbox")
        .evaluateAll((fields) => fields.map((field) => field.getBoundingClientRect().height));
    expect(await heights()).toEqual([44, 44, 44]);
    await page.setViewportSize({ height: 900, width: 390 });
    expect(await heights()).toEqual([44, 44, 44]);
  });
});
