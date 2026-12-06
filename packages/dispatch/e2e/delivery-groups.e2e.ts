/** @stack real grouping and the window's counts are the server's aggregation */
import { NETWORK_ERROR_MESSAGE } from "../web/src/api/client";
import { SESSION_GROUPS_NOT_LOADED } from "../web/src/features/delivery/SessionGroupsEditor";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { seedSessionGroupsFixture } from "./delivery-seed";
import { listTrigger, openFilterPanel, pickFromList } from "./filters";
import { pendingWrites } from "./keyed-writes";
import { landOffline, retryOffline } from "./offline-writes";
import { runPast } from "./page-clock";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

/** The Parent agent column filter's option names, as it labels them (`<value>, <n> PR(s)`).
 *  The narrowing is that column's own, so it hangs off the funnel in its header. */
async function parentAgentOptions(page: Page): Promise<string[]> {
  await page.getByRole("button", { name: /^Filter Parent agent/ }).click();
  const options = page.getByRole("listbox", { name: "Parent agent options" }).getByRole("option");
  await expect(options.first()).toBeVisible();
  const names = await options.evaluateAll((elements) =>
    elements.map((element) => element.getAttribute("aria-label") ?? "")
  );
  await page.keyboard.press("Escape");
  return names;
}

/** A `YYYY-MM-DD` date input's value for `daysAgo` days before now, in UTC. */
function utcDaysAgo(daysAgo: number): string {
  return new Date(Date.now() - daysAgo * 24 * 60 * 60 * 1000).toISOString().slice(0, 10);
}

// @pr: Live delivery: a session group is one Parent agent on the delivery page, which no other row reads.
test("grouping two sessions makes them one Parent agent @pr", async ({ browser }) => {
  await seedSessionGroupsFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await page.goto("/delivery?mode=list");
  await expect(page.getByText("3 PRs in current filter/window")).toBeVisible();
  expect(await parentAgentOptions(page)).toEqual([
    "Planner, first run, 1 PR",
    "Planner, second run, 1 PR",
    "Reviewer, 1 PR",
  ]);

  // **Edit groups** is in the panel the row's one **Filter** trigger opens.
  await openFilterPanel(page);
  await page.getByRole("button", { name: "Edit groups" }).click();
  const editor = page.getByRole("dialog", { name: "Session groups" });

  // Each session is an agent: its checkbox's label keeps the name, its live link sits beside it.
  await editor.getByRole("checkbox", { name: "Planner, first run", exact: true }).check();
  await editor.getByRole("checkbox", { name: "Planner, second run", exact: true }).check();
  await expect(
    editor.getByRole("link", { name: "Open live conversation with Planner, first run" })
  ).toHaveAttribute("href", "/agents/e2e-planner-1/live");
  await editor.getByLabel("New group name").fill("Release crew");
  await editor.getByRole("button", { name: "Create group" }).click();
  const group = editor.getByRole("group", { name: "Release crew" });
  await expect(group).toBeVisible();
  await expect(
    group.getByRole("link", { name: "Planner, second run", exact: true })
  ).toHaveAttribute("href", "/agents/e2e-planner-2/live");
  await editor.getByRole("button", { name: "Close session groups" }).click();

  await expect
    .poll(() => parentAgentOptions(page))
    .toEqual(["Release crew, 2 PRs", "Reviewer, 1 PR"]);
  const rows = page.getByRole("row", { name: /plan the (widgets|gadgets)/ });
  await expect(rows).toHaveCount(2);
  // The count of two above waited for the widgets and gadgets rows, so one read lists them.
  for (const row of await rows.all()) await expect(row).toContainText("Release crew");

  await context.close();
});

// SLOW(>=2s): a group made online over the live socket, and the page's clock run past the 30 s
// send deadline and the 30 s read bound.
// A write of a session group's card holds the card's buttons until the live update carrying it
// draws the group again (`useHoldUntilDrawn`). The browser goes offline as a member's removal is
// sent, Dispatch takes it, and the page has its answer offline with its socket gone, so that
// update never comes (`landOffline`). The card's buttons are let go at the send deadline
// (`SEND_DEADLINE_MS`), and the card says why, in the line whose Retry reads the groups again
// under the read bound and never makes the write again; back online, the group is drawn without
// the member and the line goes. A line that offers no Retry fails `retryOffline` at its Retry.
test("a session group's write whose live update cannot come is released at the send deadline, and its card says why with a Retry that reads the groups again", async ({
  browser,
}) => {
  await seedSessionGroupsFixture();
  const reason = `${SESSION_GROUPS_NOT_LOADED} ${NETWORK_ERROR_MESSAGE}.`;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const change = await landOffline(page, "**/api/v1/delivery/session-groups/*", "PATCH");
    await page.clock.install();
    await page.goto("/delivery?mode=list");
    await expect(page.getByText("3 PRs in current filter/window")).toBeVisible();
    await openFilterPanel(page);
    await page.getByRole("button", { name: "Edit groups" }).click();
    const editor = page.getByRole("dialog", { name: "Session groups" });
    await editor.getByRole("checkbox", { name: "Planner, first run", exact: true }).check();
    await editor.getByRole("checkbox", { name: "Planner, second run", exact: true }).check();
    await editor.getByLabel("New group name").fill("Release crew");
    await editor.getByRole("button", { name: "Create group" }).click();
    const card = editor.getByRole("group", { name: "Release crew" });
    const deleteGroup = card.getByRole("button", { name: "Delete group" });
    const removeMember = card.getByRole("button", { name: "Remove Planner, second run" });
    const line = card.getByRole("alert").filter({ hasText: SESSION_GROUPS_NOT_LOADED });
    // The group the live update drew, its buttons free: the create is over.
    await expect(removeMember).toBeVisible();
    await expect(deleteGroup).not.toHaveAttribute("aria-disabled");
    try {
      await removeMember.click();
      // The removal is out, the card's buttons held while it is.
      await expect(pendingWrites(page)).toBeVisible();
      await expect(deleteGroup).toHaveAttribute("aria-disabled", "true");
      change.land();
      // The removal landed: the shell's account of it goes as it lands, and the hold until the
      // live update is drawn begins in that same task, so the deadline is running.
      await expect(pendingWrites(page)).toHaveCount(0);
      await expect(deleteGroup).toHaveAttribute("aria-disabled", "true");

      await runPast(page, SEND_DEADLINE_MS);
      await expect(
        deleteGroup,
        "the card's buttons are still held past the send deadline"
      ).not.toHaveAttribute("aria-disabled");
      await retryOffline(page, line, reason, "aria-disabled");
    } finally {
      await change.online();
    }

    // Back online, the group is drawn without the member and the line goes. The line's Retry
    // read the groups again and removed nothing again.
    await expect(removeMember).toHaveCount(0);
    await expect(line).toHaveCount(0);
    expect(change.sent()).toBe(1);
  } finally {
    await context.close();
  }
});

test("the window control changes what the page counts", async ({ browser }) => {
  await seedSessionGroupsFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await page.goto("/delivery?mode=list");
  await expect(page.getByText("3 PRs in current filter/window")).toBeVisible();

  await pickFromList(listTrigger(page, "Window"), "Last 7 days");
  await expect(page).toHaveURL(/[?&]window=7d/);
  await expect(page.getByText("2 PRs in current filter/window")).toBeVisible();

  await pickFromList(listTrigger(page, "Window"), "Custom range…");
  await page.getByRole("textbox", { name: "From", exact: true }).fill(utcDaysAgo(21));
  await page.getByRole("textbox", { name: "To", exact: true }).fill(utcDaysAgo(19));
  await page.getByRole("button", { name: "Apply" }).click();
  await expect(page).toHaveURL(/[?&]from=.*&to=/);
  await expect(page.getByText("1 PR in current filter/window")).toBeVisible();

  // 120 days ago through 19 days ago spans 102 days, past the server's 84.
  await page.getByRole("textbox", { name: "From", exact: true }).fill(utcDaysAgo(120));
  await page.getByRole("button", { name: "Apply" }).click();
  await expect(page.getByRole("alert")).toHaveText(
    /^The window can span at most 84 days; this range spans \d+\.$/
  );
  await expect(page.getByText("1 PR in current filter/window")).toBeVisible();

  await context.close();
});
