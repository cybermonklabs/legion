/** @stack real The Issues page reads every project's open issues from Dispatch in board order. */
import { createIssue, createProject, patchIssue } from "./api";
import { expect, type Page, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";

async function turnOnIssuesAcross(page: Page): Promise<void> {
  await page.goto("/settings");
  await page
    .getByRole("region", { name: "Preview" })
    .getByRole("checkbox", { exact: true, name: "Issues across projects" })
    .check();
}

function issueReads(page: Page): URL[] {
  const reads: URL[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() === "GET" && url.pathname === "/api/v2/issues") reads.push(url);
  });
  return reads;
}

// SLOW(>=2s): compares a cold direct visit with Preview off and a real list load after enabling it.
test("Preview off keeps the Issues list and its code out of a direct visit", async ({ page }) => {
  await createProject({ key: "AA", name: "Alpha" });
  const issue = await createIssue({ project: "AA", title: "Prepare a field guide" });
  const reads = issueReads(page);
  const traffic = watchApiRequests(page);
  const issuesChunks: string[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (request.resourceType() === "script" && path.startsWith("/assets/IssuesAcrossPage-")) {
      issuesChunks.push(path);
    }
  });

  await page.goto("/issues");
  await expectQueriesSettled(page, traffic, async () => {
    await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();
    await expect(
      page.getByRole("navigation", { name: "Navigation" }).getByRole("link", { name: /^Issues\b/ })
    ).toHaveCount(0);
  });
  await page.getByRole("link", { name: "Back to inbox" }).click();
  await expect(page.getByRole("heading", { name: "Inbox", level: 1 })).toBeVisible();
  await page.getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { name: "Settings", exact: true }).click();
  const preview = page.getByRole("checkbox", { name: "Issues across projects", exact: true });
  await expectQueriesSettled(page, traffic, () => expect(preview).not.toBeChecked());
  expect(reads).toEqual([]);
  expect(traffic.requests.filter(({ route }) => route === "/api/v2/delivery-rank")).toEqual([]);
  expect(issuesChunks).toEqual([]);

  await preview.check();
  await page.getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { name: /^Issues\b/ }).click();
  await expectQueriesSettled(page, traffic, async () => {
    await expect(page.getByRole("row", { name: `${issue.key} Prepare a field guide` })).toBeVisible();
  });
  expect(reads.map((url) => url.searchParams.get("offset"))).toEqual(["0"]);

  expect(issuesChunks).toHaveLength(1);
});

// SLOW(>=2s): it seeds two projects and three issues, then signs in, sets the preview and opens two pages.
test("the Issues page lists open issues across projects in board order and opens one", async ({
  page,
}, testInfo) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const second = await createIssue({ project: "AA", title: "Second on the board" });
  const first = await createIssue({ project: "BB", title: "First on the board" });
  await patchIssue(first.key, { rank: { before: second.key } });
  const closed = await createIssue({ project: "BB", title: "Closed issue" });
  await patchIssue(closed.key, { status: "done" });

  await page.setViewportSize({ width: 1440, height: 900 });
  await turnOnIssuesAcross(page);
  const reads = issueReads(page);
  await page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { name: /^Issues\b/ })
    .click();
  await expect(page).toHaveURL(/\/issues$/);
  const table = page.getByRole("table", { name: "Issues across projects" });
  const rows = table.locator("[data-issue-row]");
  await expect(rows).toHaveCount(2);
  await expect(rows.nth(0)).toHaveAccessibleName(`${first.key} First on the board`);
  await expect(rows.nth(1)).toHaveAccessibleName(`${second.key} Second on the board`);
  await expect(rows.nth(0).getByRole("cell", { name: "BB", exact: true })).toBeVisible();
  await expect(rows.nth(1).getByRole("cell", { name: "AA", exact: true })).toBeVisible();
  await expect(page.getByText("2 open issues in board order.", { exact: true })).toBeVisible();
  expect(reads.map((url) => Object.fromEntries(url.searchParams))).toEqual([
    { limit: "100", offset: "0", open: "true", sort: "rank" },
  ]);
  await page.screenshot({ path: testInfo.outputPath("issues-list.png") });

  await table.getByRole("link", { name: `${second.key} Second on the board` }).click();
  await expect(page).toHaveURL(new RegExp(`/issues/${second.key}(?:/|$)`));
});

// SLOW(>=2s): it seeds 101 issues so that the list holds more than one page.
test("scrolling the Issues page uses the server cursor and draws each issue once", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "AA", name: "Alpha" });
  for (let batch = 0; batch < 10; batch++) {
    await Promise.all(
      Array.from({ length: 10 }, (_, index) =>
        createIssue({ project: "AA", title: `Ranked issue ${batch * 10 + index + 1}` })
      )
    );
  }
  const last = await createIssue({ project: "AA", title: "Last ranked issue" });

  await turnOnIssuesAcross(page);
  const reads = issueReads(page);
  await page.goto("/issues");
  await expect(page.getByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
  expect(reads.map((url) => url.searchParams.get("offset"))).toEqual(["0"]);
  const box = page.getByTestId("issues-across-scroll");
  await box.evaluate((element) => {
    element.scrollTop = element.scrollHeight;
  });
  await expect(page.getByText("101 open issues in board order.", { exact: true })).toBeVisible();
  expect(reads).toHaveLength(2);
  expect(reads[1]?.searchParams.get("cursor")).toBeTruthy();
  expect(reads[1]?.searchParams.has("offset")).toBe(false);
  await box.evaluate((element) => {
    element.scrollTop = element.scrollHeight;
  });
  await expect(page.getByRole("row", { name: `${last.key} Last ranked issue` })).toBeVisible();
  await expect(page.getByRole("button", { name: "Show more" })).toHaveCount(0);
});
