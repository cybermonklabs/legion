/** @stack real Issue writes refresh the paged List and its rank marks through the live event feed. */
import { createIssue, createProject, patchIssue } from "./api";
import { expect, type Page, type Response, test } from "./test";
import { type ApiRequests, expectQueriesSettled, watchApiRequests } from "./traffic";

async function enableIssuesAcross(page: Page): Promise<void> {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/settings");
  await page
    .getByRole("region", { name: "Preview" })
    .getByRole("checkbox", { exact: true, name: "Issues across projects" })
    .check();
}

function listOffsets(traffic: ApiRequests): (string | null)[] {
  return traffic.requests.flatMap(({ method, path }) => {
    const [pathname, query] = path.split("?", 2);
    return method === "GET" && pathname === "/api/v2/issues"
      ? [new URLSearchParams(query).has("cursor") ? "next" : new URLSearchParams(query).get("offset")]
      : [];
  });
}

function isSecondPage(response: Response): boolean {
  const url = new URL(response.url());
  return (
    response.request().method() === "GET" &&
    url.pathname === "/api/v2/issues" &&
    url.searchParams.has("cursor")
  );
}

// SLOW(>=2s): seeds 101 issues, loads both pages, and waits for two live writes.
test("a page-two edit rereads that page and closing its issue removes the row", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  for (let batch = 0; batch < 10; batch++) {
    await Promise.all(
      Array.from({ length: 10 }, (_, index) =>
        createIssue({ project: "AA", title: `List issue ${batch * 10 + index + 1}` })
      )
    );
  }
  const last = await createIssue({ project: "AA", title: "Last issue on the list" });
  await enableIssuesAcross(page);
  const traffic = watchApiRequests(page);
  await page.goto("/issues");
  await expect(page.getByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
  expect(listOffsets(traffic)).toEqual(["0"]);

  const secondPage = page.waitForResponse(isSecondPage);
  await page.getByRole("button", { name: "Show more", exact: true }).click();
  const second = await secondPage;
  expect(second.status()).toBe(200);
  expect((await second.json()).items).toEqual([expect.objectContaining({ key: last.key })]);
  await expectQueriesSettled(page, traffic, async () => {
    await expect(page.getByText("101 open issues in board order.", { exact: true })).toBeVisible();
  });
  await page.getByTestId("issues-across-scroll").evaluate((element) => {
    element.scrollTop = element.scrollHeight;
  });
  const row = page.locator(`[data-issue-row="${last.key}"]`);
  await expect(row).toHaveAccessibleName(`${last.key} Last issue on the list`);
  expect(listOffsets(traffic)).toEqual(["0", "next"]);
  const documentStart = await page.evaluate(() => performance.timeOrigin);
  traffic.reset();

  const reread = page.waitForResponse(isSecondPage);
  await patchIssue(last.key, { title: "Title changed on page two" });
  const refreshed = await reread;
  expect(refreshed.status()).toBe(200);
  expect((await refreshed.json()).items).toEqual([
    expect.objectContaining({ key: last.key, title: "Title changed on page two" }),
  ]);
  await expect(row).toHaveAccessibleName(`${last.key} Title changed on page two`);
  expect(listOffsets(traffic)).toEqual(["next"]);
  expect(await page.evaluate(() => performance.timeOrigin)).toBe(documentStart);

  await expectQueriesSettled(page, traffic, () =>
    expect(row).toHaveAccessibleName(`${last.key} Title changed on page two`)
  );
  traffic.reset();
  const firstPage = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return (
      response.request().method() === "GET" &&
      url.pathname === "/api/v2/issues" &&
      url.searchParams.get("offset") === "0"
    );
  });
  const closed = await patchIssue(last.key, { status: "done" });
  expect(closed.status).toBe("done");
  const [afterClose] = await Promise.all([firstPage, expect(row).toHaveCount(0)]);
  expect(afterClose.status()).toBe(200);
  const answer = await afterClose.json();
  expect(answer.total).toBe(100);
  expect(answer.items).toHaveLength(100);
  expect(answer.items).not.toContainEqual(expect.objectContaining({ key: last.key }));
  await expectQueriesSettled(page, traffic, async () => {
    await expect(page.getByText("100 open issues in board order.", { exact: true })).toBeVisible();
    await expect(row).toHaveCount(0);
  });
  expect(listOffsets(traffic)).toEqual(["0"]);
  expect(await page.evaluate(() => performance.timeOrigin)).toBe(documentStart);
});

// SLOW(>=2s): seeds a cross-project dependency, enables the preview, and waits for its live rank reread.
test("removing a blocker clears the inherited rank mark without a reload", async ({ page }) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const lender = await createIssue({ project: "AA", title: "Launch report", priority: 1 });
  const blocker = await createIssue({ project: "BB", title: "Prepare inputs", priority: 2 });
  await patchIssue(lender.key, { status: "todo", blocked_by: [blocker.key] });
  await patchIssue(blocker.key, { status: "todo", rank: { after: lender.key } });
  await enableIssuesAcross(page);
  const traffic = watchApiRequests(page);
  await page.goto("/issues");
  const row = page.locator(`[data-issue-row="${blocker.key}"]`);
  const rankSource = row.getByRole("link", { name: lender.key, exact: true });
  await expectQueriesSettled(page, traffic, async () => {
    await expect(row).toHaveAccessibleName(`${blocker.key} Prepare inputs`);
    await expect(row.getByText(/^Ranked by/)).toBeVisible();
    await expect(rankSource).toHaveAttribute("href", `/issues/${lender.key}`);
  });
  const documentStart = await page.evaluate(() => performance.timeOrigin);
  const rankRead = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/v2/delivery-rank"
  );
  await patchIssue(lender.key, { blocked_by: [] });
  const refreshed = await rankRead;
  expect(refreshed.status()).toBe(200);
  expect(refreshed.request().postDataJSON()).toEqual({ issues: [lender.key, blocker.key].sort() });
  expect((await refreshed.json()).order).toContainEqual(
    expect.objectContaining({ inherits: false, issue: blocker.key })
  );
  await expect(row.getByText("Own delivery rank", { exact: true })).toBeVisible();
  await expect(rankSource).toHaveCount(0);
  expect(await page.evaluate(() => performance.timeOrigin)).toBe(documentStart);
});
