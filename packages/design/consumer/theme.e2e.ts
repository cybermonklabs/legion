import AxeBuilder from "@axe-core/playwright";
import { expect, type Page, test } from "@playwright/test";

// The proposed theme on the consumer page: each of the sheet's 16 colour roles resolves to its
// value in both schemes, focus draws its ring, and axe finds nothing serious. The page follows the
// browser's colour scheme, as Dispatch does, so each row sets the scheme it reads.

/** The sheet's colour roles, light / dark (dispatch://INFRA-8370/artifact/design-sheet-md@v4). */
const ROLES: Readonly<Record<string, readonly [string, string]>> = {
  bg: ["#ffffff", "#020618"],
  surface: ["#fafaf9", "#0f172b"],
  "surface-hover": ["#efedea", "#1d293d"],
  border: ["#eceae7", "#1d293d"],
  "border-strong": ["#78716c", "#62748e"],
  text: ["#1c1917", "#f1f5f9"],
  "text-muted": ["#57534e", "#90a1b9"],
  accent: ["#1d4ed8", "#51a2ff"],
  primary: ["#155dfc", "#155dfc"],
  "on-primary": ["#ffffff", "#ffffff"],
  attention: ["#c2410c", "#ffb86a"],
  "attention-tint": ["#fff7ed", "#441306"],
  danger: ["#b91c1c", "#ff6467"],
  success: ["#166534", "#05df72"],
  progress: ["#806800", "#ffb900"],
  merged: ["#7c3aed", "#a684ff"],
};

const SCHEMES = ["light", "dark"] as const;

/** `#rrggbb` as a browser's computed colour, `rgb(r, g, b)`. */
function rgb(hex: string): string {
  const [r, g, b] = [1, 3, 5].map((at) => Number.parseInt(hex.slice(at, at + 2), 16));
  return `rgb(${r}, ${g}, ${b})`;
}

async function openTheme(page: Page, scheme: (typeof SCHEMES)[number]): Promise<void> {
  await page.emulateMedia({ colorScheme: scheme });
  await page.goto("/#theme");
  await expect(page.getByRole("heading", { name: "Colour roles" })).toBeVisible();
}

for (const scheme of SCHEMES) {
  test(`each role resolves to its sheet value in ${scheme}`, async ({ page }) => {
    await openTheme(page, scheme);
    const drawn = await page
      .locator("[data-role]")
      .evaluateAll((swatches) =>
        Object.fromEntries(
          swatches.map((swatch) => [
            swatch.getAttribute("data-role"),
            getComputedStyle(swatch).backgroundColor,
          ])
        )
      );
    const index = scheme === "light" ? 0 : 1;
    expect(drawn).toEqual(
      Object.fromEntries(Object.entries(ROLES).map(([role, values]) => [role, rgb(values[index])]))
    );
  });

  test(`a focused link draws a 2 px accent ring 2 px outside it in ${scheme}`, async ({ page }) => {
    await openTheme(page, scheme);
    const link = page.getByRole("link", { name: "Colour roles" });
    while (!(await link.evaluate((node) => node === document.activeElement))) {
      await page.keyboard.press("Tab");
    }
    const ring = await link.evaluate((node) => {
      const style = getComputedStyle(node);
      return [style.outlineStyle, style.outlineWidth, style.outlineOffset, style.outlineColor];
    });
    const accent = (ROLES["accent"] ?? [])[scheme === "light" ? 0 : 1] ?? "";
    expect(ring).toEqual(["solid", "2px", "2px", rgb(accent)]);
  });

  test(`no serious or critical axe finding in ${scheme}`, async ({ page }) => {
    await openTheme(page, scheme);
    const { violations } = await new AxeBuilder({ page }).analyze();
    expect(
      violations
        .filter(({ impact }) => impact === "serious" || impact === "critical")
        .map(({ id, nodes }) => `${id}: ${nodes.map(({ target }) => target.join(" ")).join(", ")}`)
    ).toEqual([]);
  });
}
