/** The sheet a dialog draws under itself, and the press on it that closes the dialog. A row
 *  finds it by `data-testid="dialog-backdrop"`, not by the Tailwind classes that draw it, which a
 *  restyle changes. The two dialogs whose backdrop the suite's rows press carry it: the rule's
 *  question (`features/issue/parent-status/ParentStatusDialog.tsx`) and the New issue dialog
 *  (`features/issue/CreateIssueDialog.tsx`). A dialog whose backdrop a new row presses takes it
 *  too. */

import type { Page } from "@playwright/test";

/** Presses the open dialog's backdrop at its own top left corner, which is outside the dialog's
 *  box whatever the dialog's size and wherever the window has scrolled. */
export async function pressDialogBackdrop(page: Page): Promise<void> {
  await page.getByTestId("dialog-backdrop").click({ position: { x: 4, y: 4 } });
}
