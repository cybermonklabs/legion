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

const frameOf = (page: Page) => page.getByTestId("row").locator("[data-search-frame]");

test("in a row of controls a search field is as high as the button beside it, and its frame shows the focus once", async ({
  page,
}) => {
  await open(page, 1440);
  const frame = frameOf(page);
  const field = frame.getByRole("searchbox", { name: "Search asks" });
  const look = () =>
    frame.evaluate((node) => {
      const input = node.querySelector("input");
      if (input === null) throw new Error("UNKNOWN: the frame holds no field");
      return {
        border: getComputedStyle(node).borderTopColor,
        high: node.getBoundingClientRect().height,
        outline: getComputedStyle(input).outlineStyle,
        ring: getComputedStyle(node).boxShadow.includes("0px 0px 0px 2px"),
      };
    });
  const beside = await page.getByTestId("row").getByRole("button", { name: "Close" }).boundingBox();
  expect(beside?.height).toBe(28);
  expect(await look()).toMatchObject({ high: 28, outline: "none", ring: false });
  await field.focus();
  const focus = (await expectedRoles(page, "light"))["focus"];
  expect(await look()).toEqual({ border: focus, high: 28, outline: "none", ring: true });
  await page.keyboard.type("ada");
  await expect(field).toHaveValue("ada");
});

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  test("in a row of controls a finger has 44 px of a search field that is drawn 36 px high", async ({
    page,
  }) => {
    await open(page, 390);
    const { anyCoarse } = await pointers(page);
    expect(anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
    const frame = frameOf(page);
    await frame.scrollIntoViewIfNeeded();
    const box = await frame.boundingBox();
    if (box === null) throw new Error("UNKNOWN: the frame is not drawn");
    expect(box.height).toBe(36);
    const named = (y: number) =>
      page.evaluate(([x, top]) => document.elementFromPoint(x, top)?.getAttribute("aria-label"), [
        box.x + box.width / 2,
        y,
      ] as const);
    expect([await named(box.y - 3), await named(box.y + box.height + 3)]).toEqual([
      "Search asks",
      "Search asks",
    ]);
  });

  test("a search field is 44 px high on a wide and a narrow screen", async ({ page }) => {
    await open(page, 1440);
    const { anyCoarse } = await pointers(page);
    expect(anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
    const heights = () =>
      page
        .getByRole("searchbox")
        .evaluateAll((fields) => fields.map((field) => field.getBoundingClientRect().height));
    expect(await heights()).toEqual([44, 44, 44, 44]);
    await page.setViewportSize({ height: 900, width: 390 });
    expect(await heights()).toEqual([44, 44, 44, 44]);
  });
});
