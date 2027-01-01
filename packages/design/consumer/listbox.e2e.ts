import { expect, type Page, test } from "@playwright/test";
import { tapListbox } from "./listbox-taps";

async function open(page: Page, width: number): Promise<void> {
  await page.setViewportSize({ width, height: 900 });
  await page.goto("/#listbox");
  await expect(page.getByRole("heading", { name: "Listbox" })).toBeVisible();
}

async function heights(page: Page) {
  const option = await page.getByRole("option", { name: "api" }).boundingBox();
  const action = await page.getByRole("button", { name: "Clear labels" }).boundingBox();
  return { action: Math.round(action?.height ?? 0), option: Math.round(option?.height ?? 0) };
}

async function pointer(page: Page) {
  return page.evaluate(() => ({
    anyCoarse: matchMedia("(any-pointer: coarse)").matches,
    coarse: matchMedia("(pointer: coarse)").matches,
  }));
}

test("with a mouse the listbox's rows are 28 px", async ({ page }) => {
  await open(page, 390);
  expect(await pointer(page)).toEqual({ anyCoarse: false, coarse: false });
  expect(await heights(page)).toEqual({ action: 28, option: 28 });
});

test.describe("with a finger", () => {
  test.use({ hasTouch: true });

  test("native caret, cancel and separate option and Clear taps at 390", async ({
    page,
    browserName,
  }) => {
    test.skip(browserName !== "chromium", "Chromium's native search cancel uses this input layout");
    await tapListbox(page, 390, false);
  });

  test("the listbox's rows are 36 px under an app's 44 px floor on every button", async ({
    page,
  }) => {
    await open(page, 390);
    expect(await pointer(page)).toEqual({ anyCoarse: true, coarse: true });
    const floor = await page.evaluate(() => {
      const probe = document.createElement("button");
      document.querySelector("[data-app-floor]")?.append(probe);
      const height = probe.getBoundingClientRect().height;
      probe.remove();
      return Math.round(height);
    });
    expect(floor, "the page's own 44 px floor on a plain button").toBe(44);
    expect(await heights(page)).toEqual({ action: 36, option: 36 });
  });
});
