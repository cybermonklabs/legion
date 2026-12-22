import { expect, type Page, test } from "@playwright/test";

import { expectedRoles, openPage, SCHEMES, type Scheme, seriousAxeFindings } from "./rows";

// The consumer draws Dispatch's existing roles in both schemes. The switch, focus outline and
// accessibility checks exercise the built page, independently of Dispatch's application code.

/** Each swatch's role and the background colour it draws. */
function drawnRoles(page: Page): Promise<Record<string, string>> {
  return page
    .locator("[data-role]")
    .evaluateAll((swatches) =>
      Object.fromEntries(
        swatches.map((swatch) => [
          swatch.getAttribute("data-role"),
          getComputedStyle(swatch).backgroundColor,
        ])
      )
    );
}

const openTheme = (page: Page, scheme: Scheme) =>
  openPage(page, { hash: "theme", heading: "Colour roles", scheme });

for (const scheme of SCHEMES) {
  const other: Scheme = scheme === "light" ? "dark" : "light";

  test(`each role resolves to its Dispatch value in ${scheme}`, async ({ page }) => {
    await openTheme(page, scheme);
    expect(await drawnRoles(page)).toEqual(await expectedRoles(page, scheme));
  });

  test(`the switch draws the ${other} roles in a ${scheme} browser, and the browser's again`, async ({
    page,
  }) => {
    await openTheme(page, scheme);
    await page
      .getByRole("radio", { name: other === "light" ? "Light" : "Dark", exact: true })
      .check();
    expect(await drawnRoles(page)).toEqual(await expectedRoles(page, other));
    await page.getByRole("radio", { name: "As the browser", exact: true }).check();
    expect(await drawnRoles(page)).toEqual(await expectedRoles(page, scheme));
  });

  test(`a focused link draws a 2 px focus outline 2 px outside it in ${scheme}`, async ({
    page,
  }) => {
    await openTheme(page, scheme);
    const link = page.getByRole("link", { name: "Colour roles" });
    while (!(await link.evaluate((node) => node === document.activeElement))) {
      await page.keyboard.press("Tab");
    }
    const ring = await link.evaluate((node) => {
      const style = getComputedStyle(node);
      return [style.outlineStyle, style.outlineWidth, style.outlineOffset, style.outlineColor];
    });
    const focus = (await expectedRoles(page, scheme))["focus"];
    expect(ring).toEqual(["solid", "2px", "2px", focus]);
  });

  test(`no serious or critical axe finding in ${scheme}`, async ({ page }) => {
    await openTheme(page, scheme);
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}
