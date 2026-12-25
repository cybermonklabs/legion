import { createIssue, createProject, getMyState, putIssueState } from "./api";
import { pinnedUser } from "./document-delete-processes";
import { withIssuePage } from "./issue-page-option";
import { seedUnknownIssueEvent } from "./safe-delete";
import { expect, type Locator, type Page, test } from "./test";

const failedRegion = (page: Page): Locator =>
  page.getByText(/Something went wrong in |Could not load /u);

test("safe delete: unknown event type: a page of this tree's build draws an event of a type no build knows as a readable line naming the type in Pins, History and Activity, with no TypeError", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const onA = { process: "a" } as const;
  await createProject({ key: "XU", name: "Cross build events" }, onA);
  const issue = await createIssue(
    { project: "XU", spec: "# Events\n\nThe spec.\n", title: "An event of a type no build knows" },
    onA
  );
  const type = "safe_delete.unknown_type_probe";
  const eventId = await seedUnknownIssueEvent(issue.key, type, {
    note: "Seeded as a later build's row.",
  });
  const state = (await getMyState("alice"))[issue.key];
  await putIssueState(
    issue.key,
    { dismissed: [`pinned_items:event:${eventId}`], seq: (state?.seq ?? 0) + 1 },
    { login: "alice", process: "a" }
  );
  const typeErrors: string[] = [];
  const watchErrors = (page: Page) => {
    page.on("pageerror", (error) => {
      if (/TypeError/u.test(`${error.name} ${error.message}`)) typeErrors.push(error.message);
    });
    page.on("console", (message) => {
      if (message.type() === "error" && /TypeError/u.test(message.text())) {
        typeErrors.push(message.text());
      }
    });
  };
  const named = (region: Locator) => region.getByText(type, { exact: false });

  const today = await pinnedUser(browser, "alice", "a");
  try {
    const page = await today.newPage();
    watchErrors(page);
    await page.goto(`/issues/${issue.key}/activity`);
    const activity = page.getByRole("list", { name: "Issue activity" });
    await expect(activity.or(failedRegion(page)).first()).toBeVisible();
    await expect(named(activity), "a readable line that names the type, in Activity").toBeVisible();
    await page.getByRole("tab", { exact: true, name: "Pinned" }).click();
    const pin = page
      .locator("article")
      .filter({ has: page.getByRole("button", { name: "Unpin" }) })
      .filter({ hasText: type });
    await expect(pin, "a readable line that names the type, in the margin's Pinned").toBeVisible();
    await expect(failedRegion(page), "today's issue page").toHaveCount(0);
  } finally {
    await today.close();
  }

  const outline = await pinnedUser(browser, "alice", "a");
  try {
    await withIssuePage(outline, "alice");
    const page = await outline.newPage();
    watchErrors(page);
    await page.goto(`/issues/${issue.key}/activity`);
    const history = page.getByRole("list", { name: "Issue activity" });
    await expect(history.or(failedRegion(page)).first()).toBeVisible();
    await expect(named(history), "a readable line that names the type, in History").toBeVisible();
    await expect(
      named(page.locator(`[data-pin="event:${eventId}"]`)),
      "a readable line that names the type, in the Pinned panel"
    ).toBeVisible();
    await expect(failedRegion(page), "the new issue page").toHaveCount(0);
  } finally {
    await outline.close();
  }
  expect(typeErrors, "TypeErrors the pages raised").toEqual([]);
});
