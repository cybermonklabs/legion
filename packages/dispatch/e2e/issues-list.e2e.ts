/** @stack real The Issues page lists every project's open issues in the one board order and moves them. */
import { createIssue, createProject, patchIssue } from "./api";
import { sql } from "./psql";
import { expect, type Locator, type Page, test } from "./test";

test.use({ signedIn: "bob" });

const boardOrder = async (): Promise<string[]> =>
  (
    await sql(`select string_agg(key, ',' order by rank, created_at, key collate "C") from issues`)
  ).split(",");

async function dragOnto(page: Page, grab: Locator, target: Locator): Promise<void> {
  const from = await grab.boundingBox();
  const to = await target.boundingBox();
  if (from === null || to === null) throw new Error("The rows to drag are not drawn.");
  const x = from.x + from.width / 2;
  const y = from.y + from.height / 2;
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x, y + 10);
  await page.mouse.move(x, to.y + to.height / 2, { steps: 15 });
  await page.mouse.up();
}

// SLOW(>=2s): it seeds three projects, one private, and moves issues by keyboard, by drag and after a reload.
test("a reader moves issues of two projects by keys and drag, and a hidden project's issue keeps its place", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  await createProject({ key: "HID", name: "Hidden" });
  const first = await createIssue({ project: "AA", title: "First Alpha issue" });
  const hidden = await createIssue({ project: "HID", title: "Secret hidden issue" });
  const beta = await createIssue({ project: "BB", title: "Beta issue" });
  const last = await createIssue({ project: "AA", title: "Last Alpha issue" });
  const closed = await createIssue({ project: "BB", title: "Closed Beta issue" });
  await patchIssue(closed.key, { status: "done" });
  await patchIssue(closed.key, { rank: { after: first.key } });
  await patchIssue(hidden.key, { rank: { after: closed.key } });
  await patchIssue(beta.key, { rank: { after: hidden.key } });
  await patchIssue(last.key, { rank: { after: beta.key } });
  await sql("update projects set visibility = 'private' where key = 'HID'");
  expect(await boardOrder()).toEqual([first.key, closed.key, hidden.key, beta.key, last.key]);

  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/");
  await page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { name: /^Issues\b/ })
    .click();
  await expect(page).toHaveURL(/\/issues$/);
  const table = page.getByRole("table", { name: "Issues across projects" });
  const rows = table.locator("[data-issue-row]");
  const shown = () =>
    rows.evaluateAll((all) => all.map((row) => row.getAttribute("data-issue-row")));
  await expect.poll(shown).toEqual([first.key, beta.key, last.key]);
  await expect(page.getByText(/^3 open issues in board order/)).toBeVisible();
  await expect(rows.nth(1).getByRole("cell", { name: "BB", exact: true })).toBeVisible();
  const body = page.locator("body");
  await expect(body).not.toContainText(hidden.key);
  await expect(body).not.toContainText("Secret hidden issue");

  const moved = page.waitForRequest(
    (request) =>
      request.method() === "PATCH" &&
      new URL(request.url()).pathname === `/api/v1/issues/${first.key}`
  );
  await rows.nth(0).focus();
  await page.keyboard.press("Shift+J");
  expect((await moved).postDataJSON()).toEqual({ rank: { after: beta.key } });
  await expect.poll(shown).toEqual([beta.key, first.key, last.key]);
  await expect(rows.nth(1)).toBeFocused();
  await expect.poll(boardOrder).toEqual([closed.key, hidden.key, beta.key, first.key, last.key]);

  await page.reload();
  await expect.poll(shown).toEqual([beta.key, first.key, last.key]);

  const dropped = page.waitForRequest(
    (request) =>
      request.method() === "PATCH" &&
      new URL(request.url()).pathname === `/api/v1/issues/${last.key}`
  );
  await dragOnto(page, rows.nth(2).getByRole("cell", { name: "AA", exact: true }), rows.nth(0));
  expect((await dropped).postDataJSON()).toEqual({ rank: { before: beta.key } });
  await expect.poll(shown).toEqual([last.key, beta.key, first.key]);
  await expect.poll(boardOrder).toEqual([closed.key, hidden.key, last.key, beta.key, first.key]);
  await page.reload();
  await expect.poll(shown).toEqual([last.key, beta.key, first.key]);
  await expect(body).not.toContainText(hidden.key);
});

// SLOW(>=2s): it seeds 101 issues so that the list holds more than one page.
test("scrolling the Issues page reads the next page by offset and draws each issue once", async ({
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
  const lastIssue = await createIssue({ project: "AA", title: "Last ranked issue" });
  const offsets: (string | null)[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() === "GET" && url.pathname === "/api/v2/issues") {
      offsets.push(url.searchParams.get("offset"));
    }
  });
  await page.goto("/issues");
  await expect(page.getByText(/^Showing 100 of 101 open issues in board order/)).toBeVisible();
  expect(offsets).toEqual(["0"]);
  const box = page.getByTestId("issues-across-scroll");
  await box.evaluate((element) => {
    element.scrollTop = element.scrollHeight;
  });
  await expect(page.getByText(/^101 open issues in board order/)).toBeVisible();
  expect(offsets).toEqual(["0", "100"]);
  await box.evaluate((element) => {
    element.scrollTop = element.scrollHeight;
  });
  await expect(page.getByRole("row", { name: `${lastIssue.key} Last ranked issue` })).toBeVisible();
});
