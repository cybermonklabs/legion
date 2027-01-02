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

test("with a list open in the dialog, the notice that Tab leads to stays drawn above the dialog", async ({
  page,
}) => {
  const dialog = await openDialog(page);
  await dialog.getByRole("button", { name: "Owner" }).click();
  const owners = page.getByRole("listbox", { name: "Owners" });
  await expect(owners).toBeVisible();
  const covered = await page.getByTestId("notice").evaluate((notice) => {
    const box = notice.getBoundingClientRect();
    const missed: string[] = [];
    for (const across of [0.1, 0.5, 0.9]) {
      const at = document.elementFromPoint(box.left + box.width * across, box.top + box.height / 2);
      if (at === null || !notice.contains(at))
        missed.push(`${across}: ${at?.outerHTML.slice(0, 80)}`);
    }
    return missed;
  });
  expect(covered, "the points of the notice that another part covers").toEqual([]);
  await page.keyboard.press("Escape");
  await expect(owners).toHaveCount(0);
  await dialog.getByRole("button", { name: "Close" }).focus();
  await page.keyboard.press("Tab");
  await page.keyboard.press("Tab");
  await expect(page.getByRole("button", { name: "Retry" })).toBeFocused();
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
