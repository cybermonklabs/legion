/** @stack real A signed-in reader changes a keyboard shortcut and reads the Board card's description. */
import { createIssue, createProject } from "./api";
import { expect, test } from "./test";

// SLOW(>=2s): opens the Board and changes the key in Settings on a second signed-in tab.
test("the Board card's accessible instructions use the reader's remapped move key", async ({
  page,
}) => {
  await createProject({ key: "KEYS", name: "Board keyboard hints" });
  const issue = await createIssue({ project: "KEYS", title: "Review keyboard hints" });
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/projects/KEYS/issues");
  await page.getByRole("button", { exact: true, name: "Board" }).click();
  const card = page.locator(`[data-board-card="${issue.key}"]`);
  await expect(card).toBeVisible();
  await expect(card).toHaveAccessibleDescription(/\bL\b/);

  const settings = await page.context().newPage();
  try {
    await settings.goto("/settings#keyboard-shortcuts");
    const shortcuts = settings.getByRole("region", { exact: true, name: "Keyboard shortcuts" });
    const moveNext = shortcuts.locator('[data-keymap-action="board.move-next"]');
    await expect(moveNext).toHaveCount(1);
    await moveNext.getByRole("button", { exact: true, name: "Change Shift+L" }).click();
    await settings.keyboard.press("Alt+F9");
    await expect(
      moveNext.getByRole("button", { exact: true, name: "Change Alt+F9" })
    ).toBeVisible();
  } finally {
    await settings.close();
    await page.bringToFront();
  }

  await expect(card, "the move instruction uses the saved key").toHaveAccessibleDescription(/F9/);
  await expect(card).not.toHaveAccessibleDescription(/\bL\b/);
});
