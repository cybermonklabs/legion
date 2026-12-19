import { expect, type Page, test } from "@playwright/test";
import {
  openPage,
  ROLES,
  type Role,
  roleColour,
  SCHEMES,
  type Scheme,
  seriousAxeFindings,
} from "./rows";

// The proposed theme on the consumer page: each of the sheet's 16 colour roles resolves to its
// value in both schemes, the page's switch draws either scheme whatever the browser's, focus draws
// its ring, and axe finds nothing serious. The page follows the browser's colour scheme, as
// Dispatch does, so each row sets the scheme it reads.

/** Each role's sheet value in `scheme`, as a computed colour. */
function sheetRoles(scheme: Scheme): Record<string, string> {
  return Object.fromEntries(
    (Object.keys(ROLES) as Role[]).map((role) => [role, roleColour(role, scheme)])
  );
}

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

  test(`each role resolves to its sheet value in ${scheme}`, async ({ page }) => {
    await openTheme(page, scheme);
    expect(await drawnRoles(page)).toEqual(sheetRoles(scheme));
  });

  test(`the switch draws the ${other} roles in a ${scheme} browser, and the browser's again`, async ({
    page,
  }) => {
    await openTheme(page, scheme);
    await page
      .getByRole("radio", { name: other === "light" ? "Light" : "Dark", exact: true })
      .check();
    expect(await drawnRoles(page)).toEqual(sheetRoles(other));
    await page.getByRole("radio", { name: "As the browser", exact: true }).check();
    expect(await drawnRoles(page)).toEqual(sheetRoles(scheme));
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
    expect(ring).toEqual(["solid", "2px", "2px", roleColour("accent", scheme)]);
  });

  test(`no serious or critical axe finding in ${scheme}`, async ({ page }) => {
    await openTheme(page, scheme);
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}
