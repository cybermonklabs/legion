import { expect, type Page, test } from "@playwright/test";
import { openControls, pointers, SCHEMES } from "./rows";

const NEW_SIGNS = ["attach", "chevron-up"];

const drawings = (page: Page) =>
  page.locator('[data-row^="icons"] [data-icon]').evaluateAll((icons) =>
    icons.map((icon) => {
      const svg = icon as SVGSVGElement;
      const shapes = [...svg.querySelectorAll("path")];
      const style = getComputedStyle(shapes[0] ?? svg);
      const reach = style.stroke === "none" ? 0 : Number.parseFloat(style.strokeWidth) / 2;
      const boxes = shapes.map((path) => path.getBBox());
      return {
        name: svg.dataset["icon"] ?? "",
        shapes: boxes.filter(({ height, width }) => height > 0 || width > 0).length,
        inside: boxes.every(
          ({ height, width, x, y }) =>
            x - reach >= 0 && y - reach >= 0 && x + width + reach <= 16 && y + height + reach <= 16
        ),
        line: `${style.strokeWidth} ${style.stroke === style.color ? "in the words' colour" : style.stroke}`,
      };
    })
  );

for (const scheme of SCHEMES) {
  test(`each icon draws a shape inside its 16 px box, and the signs of a message box draw the set's line in ${scheme}`, async ({
    page,
  }) => {
    await openControls(page, 1440, scheme);
    const drawn = await drawings(page);
    expect(drawn.length, "UNKNOWN: too few icons read").toBeGreaterThan(10);
    expect(
      drawn.filter(({ shapes }) => shapes === 0).map(({ name }) => name),
      "icons that draw no shape"
    ).toEqual([]);
    expect(drawn.filter(({ inside }) => !inside).map(({ name }) => name)).toEqual([]);
    expect(
      NEW_SIGNS.map((name) => drawn.find((icon) => icon.name === name)?.line),
      NEW_SIGNS.join(", ")
    ).toEqual(NEW_SIGNS.map(() => "1.5px in the words' colour"));
  });
}

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  test("a tap 20 px off the centre of an icon button of a message box presses that button", async ({
    page,
  }) => {
    await openControls(page, 390);
    const media = await pointers(page);
    expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
    await page.evaluate(() => {
      document.addEventListener("click", ({ target }) => {
        const pressed = target instanceof Element ? target.closest("button") : null;
        document.body.dataset["pressed"] = pressed?.getAttribute("aria-label") ?? "nothing";
      });
    });
    for (const name of NEW_SIGNS) {
      const button = page.getByRole("button", { exact: true, name });
      await button.evaluate((node) => node.scrollIntoView({ block: "center" }));
      const box = await button.boundingBox();
      if (box === null) throw new Error(`UNKNOWN: ${name} is not drawn`);
      await page.touchscreen.tap(box.x + box.width / 2, box.y + box.height / 2 - 20);
      await expect(page.locator("body")).toHaveAttribute("data-pressed", name);
    }
  });
});
