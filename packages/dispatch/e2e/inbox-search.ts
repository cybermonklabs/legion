/** What the Inbox search rows (`inbox-search.stub.e2e.ts`) read the page by: the address they
 *  open, the rows the list draws, the line it draws when no row is left, and the wait for the
 *  whole list. The Inbox they read, its eight questions, three authors and one credential
 *  request, is the state `stub/answers/states/inbox-search.ts` makes from the words of
 *  `inbox-search-texts.ts`.
 */
import { expect, type Locator, type Page } from "@playwright/test";

/** The address every row but the drawer's reads: the cleared assignee filter, so the question on
 *  the project document and the one on the issue the shared token made - both of which reach
 *  `MIRROR`'s own default assignee, dave - are listed beside the four Alice holds. */
export const INBOX = "/?assignee=everyone";

/** Every row the list is drawing, at either width. */
export function rows(page: Page): Locator {
  return page.locator("[data-inbox-row]");
}

/** The one line the list shows in place of its bands when no band has a row. */
export function emptyState(page: Page): Locator {
  return page.getByRole("region", { name: "Inbox empty state" });
}

/** Opens the Inbox and waits until the seeded list has been drawn, so a count taken right after
 *  a narrowing cannot be the count of a list that had not arrived yet. */
export async function openInbox(page: Page, listed: number, address = INBOX): Promise<void> {
  await page.goto(address);
  await expect(rows(page)).toHaveCount(listed);
}
