/** The sheet a dialog draws under itself, and the press on it that closes the dialog. A row
 *  finds it by the one attribute the dialogs that offer that way out carry,
 *  `data-testid="dialog-backdrop"`: the rule's question
 *  (`features/issue/parent-status/ParentStatusDialog.tsx`) and the New issue dialog
 *  (`features/issue/CreateIssueDialog.tsx`). Tailwind classes drew that sheet before, and a
 *  restyle of it would have left a row looking for a box that no longer exists. */

import type { Page } from "@playwright/test";

/** Presses the open dialog's backdrop at its own top left corner, which is outside the dialog's
 *  box whatever the dialog's size and wherever the window has scrolled. */
export async function pressDialogBackdrop(page: Page): Promise<void> {
  await page.getByTestId("dialog-backdrop").click({ position: { x: 4, y: 4 } });
}
