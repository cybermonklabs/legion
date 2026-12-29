import { expect, type Page, test } from "@playwright/test";
import { openPage, windowOfThePage } from "./rows";

async function openDialog(page: Page) {
  await openPage(page, { hash: "dialog-keys", heading: "Dialog keys", scheme: "light", width: 1440 });
  await windowOfThePage(page, 1440);
  await page.getByRole("button", { name: "Open dialog" }).click();
  const dialog = page.getByRole("dialog", { name: "Rename" });
  await expect(dialog).toBeVisible();
  return dialog;
}

test("a key pressed in a dialog reaches the page, which decides what it means", async ({
  page,
}) => {
  const dialog = await openDialog(page);
  await dialog.getByRole("button", { name: "Close" }).focus();
  await page.keyboard.press("q");
  await expect(page.getByTestId("page-keys")).toHaveText("q");
});

test("Tab leads from the dialog to the notice above it and back", async ({ page }) => {
  const dialog = await openDialog(page);
  const retry = page.getByRole("button", { name: "Retry" });
  const discard = page.getByRole("button", { name: "Discard" });
  await dialog.getByRole("button", { name: "Close" }).focus();
  await page.keyboard.press("Tab");
  await expect(retry).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(discard).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(dialog.getByRole("textbox", { name: "Name" })).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await expect(discard).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await expect(retry).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await expect(dialog.getByRole("button", { name: "Close" })).toBeFocused();
});

test("Escape closes the part that holds the focus, not the dialog under it", async ({ page }) => {
  const dialog = await openDialog(page);
  await dialog.getByRole("button", { name: "Choices" }).click();
  const menu = page.getByRole("menu", { name: "Choices" });
  await expect(menu).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(menu).toBeHidden();
  await expect(dialog).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
});
