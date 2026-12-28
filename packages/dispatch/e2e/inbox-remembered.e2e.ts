/** @stack real Restore the signed-in reader's picks on a fresh Inbox URL, not a history replay. */
import { openAgents } from "./agents";
import { openFilterPanel, shutDisplayMenu } from "./filters";
import { clearAssigneeFilter, closeAssigneeFilter } from "./inbox-filter";
import { inboxRow } from "./inbox-pane";
import { sidebarInbox } from "./inbox-threads";
import { chooseView, openField, seedEveryField } from "./inbox-view";
import { expect, test } from "./test";

test("the sidebar, reload and new tab restore my view, a shared link wins, and Clear forgets the filters", async ({ page, context }) => {
  const { rows } = await seedEveryField();
  const approval = rows.find((row) => row.type === "approval");
  if (!approval) throw new Error("the shared link needs an approval");
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/");
  await clearAssigneeFilter(page);
  await closeAssigneeFilter(page);
  const choices = await openField(page, "type");
  await choices.getByRole("option", { name: /^Question,/ }).click();
  await page.keyboard.press("Escape");
  await expect(choices).toHaveCount(0);
  await page.keyboard.press("Escape");
  await chooseView(page, "Sort by", "priority-rank");
  await chooseView(page, "Group by", "priority-rank");
  await shutDisplayMenu(page);
  const kept = ({ searchParams }: URL) => searchParams.get("type") === "question" &&
    searchParams.get("assignee") === "everyone" && searchParams.get("sort") === "priority-rank" &&
    searchParams.get("group") === "priority-rank";
  await expect(page).toHaveURL(kept);
  await openAgents(page);
  await sidebarInbox(page).click();
  await expect(page).toHaveURL(kept);
  await expect(inboxRow(page, approval.id)).toHaveCount(0);
  await page.evaluate(() => history.replaceState(history.state, "", "/"));
  await page.reload();
  await expect(page).toHaveURL(kept);
  const second = await context.newPage();
  try {
    await second.goto("/");
    await expect(second).toHaveURL(kept);
    await second.goto("/?type=approval");
    await expect(inboxRow(second, approval.id)).toBeVisible();
    await expect(second.locator("[data-inbox-row]")).toHaveCount(1);
    await second.goto("/");
    await expect(second).toHaveURL(kept);
    const filter = await openFilterPanel(second);
    await filter.getByRole("button", { name: "Clear filters" }).click();
    await expect(inboxRow(second, approval.id)).toBeVisible();
  } finally {
    await second.close();
  }
  await page.goto("/");
  await expect(inboxRow(page, approval.id)).toBeVisible();
  await expect(page).toHaveURL(({ searchParams }) => !searchParams.has("type") && !searchParams.has("assignee"));
});
