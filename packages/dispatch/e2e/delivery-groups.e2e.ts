/** @stack real grouping and the window's counts are the server's aggregation */
import { seedSessionGroupsFixture } from "./delivery-seed";
import { openEvalsTimeline } from "./evals-tab";
import { listTrigger, openFilterPanel, pickFromList } from "./filters";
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
  // The session groups are edited from the Filter panel of the Evals tab's merge timeline.
  await openEvalsTimeline(page, "mode=list");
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

test("the window control changes what the page counts", async ({ browser }) => {
  await seedSessionGroupsFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  // The window is the Evals tab's header's, which its merge timeline reads.
  await openEvalsTimeline(page, "mode=list");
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
