import AxeBuilder from "@axe-core/playwright";
import { expect, type Page, test } from "@playwright/test";

import { EXPECTED_COLOURS } from "./expected-colours";

// The consumer draws Dispatch's existing roles in both schemes. The switch, focus outline and
// accessibility checks exercise the built page, independently of Dispatch's application code.

const SCHEMES = ["light", "dark"] as const;
type Scheme = (typeof SCHEMES)[number];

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

/** Normalize the fixture colours with the same browser that draws the swatches. */
async function expectedRoles(page: Page, scheme: Scheme): Promise<Record<string, string>> {
  const index = scheme === "light" ? 0 : 1;
  const values = Object.fromEntries(
    Object.entries(EXPECTED_COLOURS).map(([role, pair]) => [role, pair[index]])
  );
  return page.evaluate((colours) => {
    const probe = document.createElement("span");
    document.body.append(probe);
    const result = Object.fromEntries(
      Object.entries(colours).map(([role, colour]) => {
        probe.style.color = colour;
        return [role, getComputedStyle(probe).color];
      })
    );
    probe.remove();
    return result;
  }, values);
}

async function openTheme(page: Page, scheme: Scheme): Promise<void> {
  await page.emulateMedia({ colorScheme: scheme });
  await page.goto("/#theme");
  await expect(page.getByRole("heading", { name: "Colour roles" })).toBeVisible();
}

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
    const { violations } = await new AxeBuilder({ page }).analyze();
    expect(
      violations
        .filter(({ impact }) => impact === "serious" || impact === "critical")
        .map(({ id, nodes }) => `${id}: ${nodes.map(({ target }) => target.join(" ")).join(", ")}`)
    ).toEqual([]);
  });
}
