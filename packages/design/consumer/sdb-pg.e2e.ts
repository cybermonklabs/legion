import { expect, type Page, test } from "@playwright/test";
import { openPage } from "./rows";

const fold = (page: Page, name: string) => page.getByRole("button", { name, exact: true });

const where = (page: Page) =>
  page.evaluate(() => {
    const active = document.activeElement;
    const words = (active?.textContent ?? "").trim().slice(0, 30);
    const html = (active?.outerHTML ?? "").replace(/\s+/g, " ").slice(0, 220);
    const parent = (active?.parentElement?.outerHTML ?? "").replace(/\s+/g, " ").slice(0, 120);
    return `${active?.tagName ?? "none"} "${words}" hasFocus=${document.hasFocus()} html=${html} parent=${parent}`;
  });

test("sdb probe: where Shift+Tab and Tab take the focus from the Review fold", async ({ page }) => {
  await openPage(page, {
    hash: "property-group",
    heading: "Property groups",
    scheme: "light",
    width: 1024,
  });
  const control = fold(page, "Review");
  const steps: string[] = [];
  await control.focus();
  steps.push(`focus: ${await where(page)}`);
  await page.keyboard.press("Shift+Tab");
  steps.push(`shift+tab: ${await where(page)}`);
  await page.keyboard.press("Tab");
  steps.push(`tab: ${await where(page)}`);
  await control.click();
  await control.click();
  steps.push(`after two clicks: ${await where(page)}`);
  await control.focus();
  steps.push(`focus again: ${await where(page)}`);
  await page.keyboard.press("Shift+Tab");
  steps.push(`shift+tab again: ${await where(page)}`);
  await page.keyboard.press("Tab");
  steps.push(`tab again: ${await where(page)}`);
  const chip = page.getByRole("button", { name: "Envoy listener" });
  await chip.focus();
  steps.push(`chip focus: ${await where(page)}`);
  await page.keyboard.press("Shift+Tab");
  steps.push(`chip shift+tab: ${await where(page)}`);
  await page.keyboard.press("Tab");
  steps.push(`chip tab: ${await where(page)}`);
  await page.keyboard.press("Tab");
  steps.push(`chip tab tab: ${await where(page)}`);
  expect(steps).toEqual([]);
});
