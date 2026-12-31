import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectedRoles, openPage, pointers, SCHEMES } from "./rows";

const example = (page: Page, name: string): Locator =>
  page.locator(`[data-inline-example="${name}"]`).getByRole("button");

async function colour(page: Page, value: string): Promise<string> {
  return page.evaluate((value) => {
    const probe = document.createElement("span");
    probe.style.color = value;
    document.body.append(probe);
    const result = getComputedStyle(probe).color;
    probe.remove();
    return result;
  }, value);
}

for (const scheme of SCHEMES) {
  test(`inline actions keep their colours and held focus without an application stylesheet in ${scheme}`, async ({
    page,
  }) => {
    await openPage(page, { hash: "inline", heading: "Inline actions", scheme, width: 1440 });
    const roles = await expectedRoles(page, scheme);
    const muted = roles["page-muted"];
    const ink = roles["page-ink"];
    if (muted === undefined || ink === undefined)
      throw new Error("The theme omits the page colours");
    const more = example(page, "show-more");
    const app = example(page, "retry-app");
    const paper = example(page, "retry-page");
    await page.mouse.move(0, 0);
    await expect(more).toHaveCSS("color", muted);
    await expect(paper).toHaveCSS("color", ink);
    await expect(app).toHaveCSS(
      "color",
      await colour(
        page,
        scheme === "light" ? "oklch(50% .134 242.749)" : "oklch(74.6% .16 232.661)"
      )
    );
    await app.hover();
    await expect(app).toHaveCSS(
      "color",
      await colour(
        page,
        scheme === "light" ? "oklch(39.1% .09 240.876)" : "oklch(82.8% .111 230.318)"
      )
    );
    await more.locator("span").last().click();
    await app.click();
    await paper.click();
    const presses = page.getByRole("status");
    await expect(presses).toHaveText("Presses: 3");
    for (const name of ["pending", "refused"]) {
      const held = example(page, name);
      await expect(held).toHaveCSS("opacity", "0.5");
      await held.click({ force: true });
      await held.focus();
      await page.keyboard.press("Enter");
      await page.keyboard.press("Space");
      await expect(held).toBeFocused();
      await expect(presses).toHaveText("Presses: 3");
    }
    await expect(example(page, "refused")).toHaveAccessibleDescription(
      "References are unavailable"
    );
    await more.focus();
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Tab");
    await expect(more).toBeFocused();
    expect(
      await more.evaluate((node) => {
        const style = getComputedStyle(node);
        return style.outlineStyle !== "none" && Number.parseFloat(style.outlineWidth) > 0;
      }),
      "the inline action retains a visible keyboard focus outline"
    ).toBe(true);
  });
}

test.describe("inline actions with touch", () => {
  test.use({ hasTouch: true });

  test("narrow inline actions keep reachable touch targets without an application stylesheet", async ({
    page,
  }) => {
    await openPage(page, {
      hash: "inline",
      heading: "Inline actions",
      scheme: "light",
      width: 390,
    });
    expect((await pointers(page)).anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(
      true
    );
    for (const name of ["show-more", "retry-app", "retry-page", "pending", "refused"]) {
      const button = example(page, name);
      const box = await button.boundingBox();
      expect(box?.width, `${name} touch width`).toBeGreaterThanOrEqual(44);
      expect(box?.height, `${name} touch height`).toBeGreaterThanOrEqual(44);
    }
    await expect(example(page, "show-more")).toHaveCSS("padding-top", "6px");
    await expect(example(page, "show-more")).toHaveCSS("padding-bottom", "6px");
    await example(page, "show-more").tap();
    await expect(page.getByRole("status")).toHaveText("Presses: 1");
  });
});
