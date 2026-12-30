import { expect, type Page, test } from "@playwright/test";
import { openPage, windowOfThePage } from "./rows";

async function openDialog(page: Page) {
  await openPage(page, {
    hash: "dialog-keys",
    heading: "Dialog keys",
    scheme: "light",
    width: 1440,
  });
  await windowOfThePage(page, 1440);
  await page.getByRole("button", { name: "Open dialog" }).click();
  const dialog = page.getByRole("dialog", { name: "Rename" });
  await expect(dialog.getByRole("textbox", { name: "Name" })).toBeFocused();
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

test("Tab leads from the dialog to each control the browser stops at in the parts above it, and back", async ({
  page,
}) => {
  const dialog = await openDialog(page);
  const quote = page.getByRole("button", { name: "Quote reply" });
  const retry = page.getByRole("button", { name: "Retry" });
  const discard = page.getByRole("button", { name: "Discard" });
  const later = page.getByRole("radio", { name: "Later" });
  const name = dialog.getByRole("textbox", { name: "Name" });
  const close = dialog.getByRole("button", { name: "Close" });
  await close.focus();
  for (const control of [quote, retry, discard, later, name]) {
    await page.keyboard.press("Tab");
    await expect(control).toBeFocused();
  }
  for (const control of [later, discard, retry, quote, close]) {
    await page.keyboard.press("Shift+Tab");
    await expect(control).toBeFocused();
  }
});
