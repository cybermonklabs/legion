/** The Inbox the keyboard rows are read against: the asks they walk, the reading pane they step
 *  into, and the moves a row makes before it presses a key. Shared by `keyboard-inbox.e2e.ts`
 *  and the stubbed rows of that family (`keyboard-inbox.stub.e2e.ts`), whose states write the
 *  same words from `keyboard-inbox-texts.ts`. */
import { expect, type Locator, type Page } from "@playwright/test";

import {
  createAsk,
  createIssue,
  createProject,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { askControls, paneScroller, selectRow } from "./inbox-pane";
import {
  HANDOVER,
  INBOX_PROJECT,
  INBOX_TITLES,
  inboxQuestion,
  PANE_PROJECT,
  type PaneSeed,
  RETRY,
  RETRY_QUESTION,
  session,
} from "./keyboard-inbox-texts";
import { hasReadingPane } from "./reading-pane";

/** Three asks on three issues, so each row's `Select <owner>` checkbox has its own name. */
export async function seedInbox(): Promise<void> {
  await createProject(INBOX_PROJECT);
  for (const title of INBOX_TITLES) {
    const issue = await createIssue({ project: INBOX_PROJECT.key, title });
    await createAsk(issue.key, { question: inboxQuestion(title) }, session);
  }
}

// The keymap binds only once sign-in resolves (`AuthGate` renders a skeleton until
// `/auth/whoami` answers), so a key pressed before the page renders reaches no handler.
export async function openInbox(page: Page, rows = 3): Promise<void> {
  await page.goto("/");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(rows);
  await page.locator("body").focus();
}

export async function askIdOf(page: Page, index: number): Promise<string> {
  const id = await page.locator("[data-inbox-row]").nth(index).getAttribute("data-inbox-row");
  expect(id).not.toBeNull();
  return id as string;
}

/**
 * Marks the rows the reader walks from the keyboard, starting where the Inbox left them.
 *
 * `x` marks the row the reader is on: with the reading column that is the row the column is
 * showing, which the Inbox selects for them when it opens, so the walk starts there; without
 * it, it is the row holding the focus, which `j` has to reach first.
 */
export async function markFromKeyboard(page: Page, count: number): Promise<void> {
  for (let index = 0; index < count; index += 1) {
    if (index > 0 || !hasReadingPane(page)) await page.keyboard.press("j");
    await page.keyboard.press("x");
  }
}

/** Puts the reader on a row: the focus on it and, with the reading column on, the selection the
 *  column follows, which is what `x` and `h` act on there. */
export async function goToRow(page: Page, index: number): Promise<void> {
  const row = page.locator("[data-inbox-row]").nth(index);
  await selectRow(page, await askIdOf(page, index));
  await row.focus();
}

/** The Snooze the reader reaches for one question: the head's, of the pane its row opens -
 *  beside the list from 1280 px, in place of it below - since a short row carries none. */
export async function rowSnooze(page: Page, askId: string): Promise<Locator> {
  return (await askControls(page, askId)).locator("[data-inbox-snooze]");
}

/** Two questions, in the order the Inbox lists them (the issue's priority first): a request to
 *  approve a long document, and a question in no document. */
export async function seedPane(): Promise<PaneSeed> {
  await createProject(PANE_PROJECT);
  const handover = await createIssue({
    project: PANE_PROJECT.key,
    spec: HANDOVER.spec,
    title: HANDOVER.title,
  });
  await patchIssue(handover.key, { priority: HANDOVER.priority });
  const approval = withOpenedAsk(
    await requestApproval(handover.primary_artifact_id, { summary: HANDOVER.summary }, session)
  );
  const retry = await createIssue({ project: PANE_PROJECT.key, title: RETRY.title });
  await patchIssue(retry.key, { priority: RETRY.priority });
  const card = await createAsk(
    retry.key,
    { options: RETRY.options.map(({ label }) => ({ label })), question: RETRY_QUESTION },
    session
  );
  return { approvalAskId: approval.ask.id, cardAskId: card.id };
}

/** Opens the Inbox on both seeded rows with the pane beside them. The assignee filter is
 *  cleared, so a request to approve a document nobody holds is listed like any other question. */
export async function openPane(page: Page, seed: PaneSeed): Promise<void> {
  await page.goto("/?assignee=everyone");
  const rows = page.locator("[data-inbox-row]");
  await expect(rows).toHaveCount(2);
  await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", seed.approvalAskId);
  await expect(rows.nth(1)).toHaveAttribute("data-inbox-row", seed.cardAskId);
  await expect(paneScroller(page)).toBeVisible();
  await page.locator("body").focus();
}
