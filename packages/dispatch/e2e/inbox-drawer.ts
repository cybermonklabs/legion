/** The drawer the Inbox opens as, and the question it is read over. Shared by
 *  `inbox-drawer.e2e.ts` and the rows of that family which run against a recording
 *  (`inbox-drawer.stub.e2e.ts`). */
import { expect, type Locator, type Page, type TestInfo } from "@playwright/test";

import { createAsk, createIssue, createProject } from "./api";
import { COMPACT_VIEWPORT_WIDTH } from "./inbox-threads";

export const session = {
  actor: { id: "e2e-inbox-drawer", kind: "session" as const },
  as: "agent" as const,
};

export async function seedAsk(question: string): Promise<{ askId: string; issueKey: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Drawer issue" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question },
    session
  );
  return { askId: ask.id, issueKey: issue.key };
}

export function drawer(page: Page) {
  return page.getByRole("dialog", { name: "Inbox" });
}

/**
 * Opens the drawer's row `rowId` so it draws its card: in the drawer one row is open at a time
 * and every other row is the short row with its mark checkbox (the design's Part 2, 9.1;
 * `header-ask-card.e2e.ts` row 58). The drawer itself is open before this is called, and the
 * press lands on the row's own age, which is no control of the row's.
 */
export async function openDrawerRow(page: Page, rowId: string): Promise<void> {
  const row = drawer(page).locator(`[data-inbox-row="${rowId}"]`).first();
  await expect(row, `the drawer's row ${rowId}`).toBeVisible();
  const card = row.locator("[data-ask-card], [data-inbox-thread-body]").first();
  // A row already open draws its card, and a press on it would close it again.
  if (!(await card.isVisible())) await row.locator("time").first().click();
  await expect(card, `the drawer's row ${rowId}, opened as its card`).toBeVisible();
}

/**
 * The button that opens the drawer. The shell draws it at one of two widths and both carry one
 * name on this surface: the navigation rail's Peek beside its Inbox entry from
 * `COMPACT_VIEWPORT_WIDTH` up, and below that the compact top bar's own Peek beside the bar's
 * Inbox count (`web/src/app.tsx`, `features/sidebar/Sidebar.tsx`). The rail is the only
 * `Navigation` landmark, so above the fold the name is read inside it; the top bar is no
 * landmark at all, so the phone reads it in the header.
 */
export function peekTrigger(page: Page): Locator {
  const name = "Peek at the inbox without leaving this page";
  if ((page.viewportSize()?.width ?? 0) >= COMPACT_VIEWPORT_WIDTH) {
    return page.getByRole("navigation", { name: "Navigation" }).getByRole("button", { name });
  }
  return page.locator("header").first().getByRole("button", { name });
}

export async function attachShot(page: Page, testInfo: TestInfo, name: string): Promise<string> {
  const path = testInfo.outputPath(`${name}-${testInfo.project.name}.png`);
  await page.screenshot({ path });
  await testInfo.attach(`${name} (${testInfo.project.name})`, { contentType: "image/png", path });
  return path;
}
