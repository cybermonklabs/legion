/** The pages the global keyboard rows are read against: two questions in the Inbox and a board
 *  of six cards. Shared by `keyboard.e2e.ts` and the stubbed rows of that family
 *  (`keyboard.stub.e2e.ts`); the words both are seeded with are in `keyboard-texts.ts`. */
import { expect, type Page } from "@playwright/test";

import { createIssue, createProject, patchIssue } from "./api";
import { BOARD_CARDS, type BoardCard, KEYBOARD_PROJECT } from "./keyboard-texts";

// This spec runs in `chromium` alone, at its 1280 px viewport, so the Inbox always draws its
// reading column: the questions are short rows, and the selected one's card is in the column
// beside them (`e2e/inbox-pane.ts`).
export async function openInbox(page: Page, rows = 2): Promise<void> {
  await page.goto("/");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(rows);
  await page.locator("body").focus();
}

/** Presses `key` on the page's body once the shell is on the page, which is when its keymap
 *  listens. The shell mounts only after the viewer's read answers (`AuthGate`, which waits on
 *  `/auth/whoami`), and Playwright's `goto` returns at the document's `load`, before that: a key
 *  pressed in between reaches no listener and is lost. */
export async function pressOnceTheShellListens(page: Page, key: string): Promise<void> {
  await expect(page.getByTestId("app-shell")).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(key);
}

/** Todo: Alpha, Bravo, Charlie; In progress: Delta; Retro: Echo, Foxtrot - the board seed. */
export async function seedBoard() {
  await createProject(KEYBOARD_PROJECT);
  const seed = async ({ title, status }: BoardCard) => {
    const issue = await createIssue({ project: KEYBOARD_PROJECT.key, title });
    await patchIssue(issue.key, { status });
    return issue;
  };
  return {
    alpha: await seed(BOARD_CARDS.alpha),
    bravo: await seed(BOARD_CARDS.bravo),
    charlie: await seed(BOARD_CARDS.charlie),
    delta: await seed(BOARD_CARDS.delta),
    echo: await seed(BOARD_CARDS.echo),
    foxtrot: await seed(BOARD_CARDS.foxtrot),
  };
}

export async function openBoard(page: Page): Promise<void> {
  await page.goto("/projects/CORE");
  await page.getByRole("button", { name: "Board" }).click();
  await expect(page.getByRole("region", { name: "Todo" }).getByRole("article")).toHaveCount(3);
  await page.locator("body").focus();
}
