import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectPressAreas } from "./press-areas";
import { expectedRoles, openPage, pointers, SCHEMES, seriousAxeFindings } from "./rows";

const ACTS = ["Accept", "Edit", "Reject"] as const;

const open = (page: Page, width: number, scheme: (typeof SCHEMES)[number] = "light") =>
  openPage(page, { hash: "compact-buttons", heading: "Compact buttons", scheme, width });

const row = (page: Page, name: "palette" | "theme") => page.locator(`[data-row="${name}"]`);

const looks = (acts: Locator) =>
  acts.evaluateAll((buttons) =>
    buttons.map((button) => {
      const { backgroundColor, borderTopColor, color } = getComputedStyle(button);
      return { border: borderTopColor, face: backgroundColor, words: color };
    })
  );

const colours = (page: Page, names: readonly string[]) =>
  page.evaluate((roles) => {
    const probe = document.createElement("span");
    document.body.append(probe);
    const found = roles.map((role) => {
      probe.style.color = `var(--color-${role})`;
      return getComputedStyle(probe).color;
    });
    probe.remove();
    return found;
  }, names);

const PALETTES = {
  theme: ["surface", "border-strong", "text", "success", "danger"],
  palette: ["page-paper", "page-hair", "page-ink", "page-passed", "page-failed"],
} as const;

for (const scheme of SCHEMES) {
  test(`the compact buttons draw the theme's colours, and a palette's inside its scope, in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1440, scheme);
    for (const name of ["theme", "palette"] as const) {
      const [face, edge, ink, passed, failed] = await colours(page, PALETTES[name]);
      expect(new Set([face, edge, ink, passed, failed]).size, "UNKNOWN: colours alike").toBe(5);
      expect(await looks(row(page, name).getByRole("button")), name).toEqual([
        { border: passed, face, words: passed },
        { border: edge, face, words: ink },
        { border: edge, face, words: failed },
      ]);
    }
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}

for (const [width, height] of [
  [390, 36],
  [1440, 28],
] as const) {
  test(`at ${width} px a compact button is ${height} px high with words of 12 px and sides of 8 px, and shows the shared focus ring`, async ({
    page,
  }) => {
    await open(page, width);
    const { focus } = await expectedRoles(page, "light");
    for (const name of ACTS) {
      const act = row(page, "theme").getByRole("button", { name });
      const drawn = await act.evaluate((button) => {
        const style = getComputedStyle(button);
        return {
          corner: style.borderTopLeftRadius,
          height: button.getBoundingClientRect().height,
          sides: [style.paddingLeft, style.paddingRight],
          type: style.fontSize,
        };
      });
      expect(drawn, name).toEqual({
        corner: "6px",
        height,
        sides: ["8px", "8px"],
        type: "12px",
      });
      await act.focus();
      await page.keyboard.press("Shift");
      const ring = await act.evaluate((button) => {
        const style = getComputedStyle(button);
        return `${style.outlineWidth} ${style.outlineStyle} ${style.outlineColor} ${style.outlineOffset}`;
      });
      expect(ring, name).toBe(`2px solid ${focus} 2px`);
    }
  });
}

test("a held compact button keeps the focus and runs no press", async ({ page }) => {
  await open(page, 1440);
  const accept = row(page, "theme").getByRole("button", { name: "Accept" });
  await accept.click();
  await expect(page.getByRole("status")).toHaveText("Pressed: Accept");
  await page.getByRole("button", { name: "Hold them" }).click();
  const reject = row(page, "theme").getByRole("button", { name: "Reject" });
  await reject.focus();
  await page.keyboard.press("Enter");
  await expect(reject).toBeFocused();
  await expect(reject).toHaveAttribute("aria-disabled", "true");
  await expect(page.getByRole("status")).toHaveText("Pressed: Accept");
});

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  for (const width of [390, 1440]) {
    test(`compact buttons 8 px apart keep press areas of 44 px of their own at ${width} px`, async ({
      page,
    }) => {
      await open(page, width);
      const media = await pointers(page);
      expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
      for (const name of ["theme", "palette"] as const) {
        await expectPressAreas(row(page, name).getByRole("button"), ACTS.length);
      }
    });
  }
});
