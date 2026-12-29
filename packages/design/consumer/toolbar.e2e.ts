import { expect, type Page, test } from "@playwright/test";
import { expectedRoles, openPage, pointers, SCHEMES, seriousAxeFindings } from "./rows";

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

for (const [width, high] of [
  [1440, 28],
  [390, 36],
] as const) {
  test(`every toolbar button is ${high} px tall with 6 px corners at ${width} px`, async ({
    page,
  }) => {
    await open(page, width);
    const faces = await page.evaluate(() =>
      [...document.querySelectorAll("main button")].map((button) => {
        const look = getComputedStyle(button);
        return {
          corners: [
            look.borderTopLeftRadius,
            look.borderTopRightRadius,
            look.borderBottomRightRadius,
            look.borderBottomLeftRadius,
          ].join(" "),
          high: Math.round(button.getBoundingClientRect().height),
          name: `${button.closest("section")?.ariaLabel} ${button.ariaLabel ?? button.textContent}`,
        };
      })
    );
    expect(faces.length).toBe(36);
    expect(
      faces
        .filter((face) => face.high !== high)
        .map(({ name, high: drawn }) => `${name} is ${drawn} px tall`)
    ).toEqual([]);
    expect(
      faces
        .filter((face) => !/^(6px|0px)( (6px|0px)){3}$/.test(face.corners))
        .map(({ name, corners }) => `${name} has ${corners}`)
    ).toEqual([]);
    const cornersOf = (name: string) =>
      faces.find((face) => face.name.endsWith(name))?.corners ?? "no such button";
    expect(cornersOf("Filtered")).toBe("6px 0px 0px 6px");
    expect(cornersOf("Clear filters")).toBe("0px 6px 6px 0px");
  });
}

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  for (const width of [1440, 390]) {
    test(`each toolbar button keeps a 44 px target of its own at ${width} px`, async ({ page }) => {
      await open(page, width);
      const { anyCoarse } = await pointers(page);
      expect(anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
      const targets = await page.evaluate(() =>
        [...document.querySelectorAll("main button")].map((button) => {
          const face = button.getBoundingClientRect();
          const before = getComputedStyle(button, "::before");
          let [across, down] = [face.width, face.height];
          if (before.position === "absolute") {
            across = Math.max(across, Number.parseFloat(before.width));
            down = Math.max(down, Number.parseFloat(before.height));
          }
          const x = face.left + face.width / 2;
          const y = face.top + face.height / 2;
          return {
            name: `${button.closest("section")?.ariaLabel} ${button.ariaLabel ?? button.textContent}`,
            left: x - across / 2,
            right: x + across / 2,
            top: y - down / 2,
            bottom: y + down / 2,
          };
        })
      );
      expect(targets.length).toBe(36);
      expect(
        targets
          .filter(({ left, right, top, bottom }) => right - left < 44 || bottom - top < 44)
          .map(({ name }) => name)
      ).toEqual([]);
      const shared = targets.flatMap((one, index) =>
        targets
          .slice(index + 1)
          .filter(
            (other) =>
              Math.min(one.right, other.right) - Math.max(one.left, other.left) > 0.5 &&
              Math.min(one.bottom, other.bottom) - Math.max(one.top, other.top) > 0.5
          )
          .map((other) => `${one.name} and ${other.name}`)
      );
      expect(shared).toEqual([]);
    });
  }
});
