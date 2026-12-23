/** The Inbox keeps the view a reader sets - its filters, its sort and its grouping - for their
 *  browser until they clear it (`features/inbox/remembered-view.ts`): a visit from the
 *  sidebar, a reload and a new tab open on it, and **Clear filters** forgets the filters.
 *  @stack real the stored view is kept per login, which the server's sign-in names, and each
 *  visit, reload and new tab reads the Inbox from the server again
 */
import type { Page } from "@playwright/test";

import { shutDisplayMenu } from "./filters";
import { closeAssigneeFilter, pickAssignee } from "./inbox-filter";
import { chooseView } from "./inbox-view";
import { expect, test } from "./test";
import { asUser } from "./users";

/** The sidebar's Inbox link, whose count rides in its name. */
function sidebarInbox(page: Page) {
  return page.getByRole("navigation", { name: "Navigation" }).getByRole("link", { name: /^Inbox/ });
}

/** The view the page's address names, without the row the reading column picked: from
 *  1280 px the column picks the top row by itself and writes it as `?item=`. */
function viewOf(page: Page): string {
  const params = new URL(page.url()).searchParams;
  params.delete("item");
  return params.toString();
}

/** The chips the bar draws for the filters that are on, each named for what its press does. */
function chips(page: Page) {
  return page.getByRole("button", { name: /^Remove .* filter$/ });
}

test("the Inbox opens on the view the reader set until they clear its filters", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/");
    await pickAssignee(page, "Unassigned");
    await closeAssigneeFilter(page);
    await chooseView(page, "Group by", "project");
    await shutDisplayMenu(page);
    await expect(page).toHaveURL(/[?&]assignee=/);
    await expect(page).toHaveURL(/[?&]group=project/);
    const view = viewOf(page);

    // Leaving and coming back from the sidebar, whose link names no view.
    await page.goto("/agents");
    await sidebarInbox(page).click();
    await expect.poll(() => viewOf(page)).toBe(view);
    await expect(chips(page)).not.toHaveCount(0);

    // A reload of the plain address, and a new tab of the same browser.
    await page.goto("/");
    await expect.poll(() => viewOf(page)).toBe(view);
    const tab = await context.newPage();
    await tab.goto("/");
    await expect.poll(() => viewOf(tab)).toBe(view);
    await tab.close();

    // Clear filters forgets the filters; the grouping is a View choice and stays.
    await page.getByRole("button", { exact: true, name: "Clear filters" }).click();
    await expect(page).not.toHaveURL(/[?&]assignee=/);
    await page.goto("/");
    await expect(page).toHaveURL(/[?&]group=project/);
    await expect(page).not.toHaveURL(/[?&]assignee=/);
    await expect(chips(page)).toHaveCount(0);
  } finally {
    await context.close();
  }
});
