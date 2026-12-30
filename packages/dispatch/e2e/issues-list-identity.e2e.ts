/** @stack real The Issues page holds to the signed-in reader across a same-browser account change. */
import { createIssue, createProject, sessionCookie } from "./api";
import { expect, type Page, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";

async function turnOnIssuesAcross(page: Page): Promise<void> {
  await page.goto("/settings");
  const preview = page.getByRole("region", { name: "Preview" });
  await preview.getByText("Issues across projects", { exact: true }).click();
  await expect(
    preview.getByRole("checkbox", { exact: true, name: "Issues across projects" })
  ).toBeChecked();
}

// SLOW(>=2s): it seeds two projects and signs a second account in through the real app.
test("a sign-in by another account in the same browser drops the first reader's rows before the new list arrives", async ({
  page,
  context,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const mine = await createIssue({ project: "AA", title: "Signed-in reader's issue" });

  await turnOnIssuesAcross(page);
  await page.goto("/issues");
  await expect(
    page.getByRole("row", { name: `${mine.key} Signed-in reader's issue` })
  ).toBeVisible();

  // Hold the next list read so the window between the account change and the new list is observable.
  const listHeld = { release: () => {} };
  const waiting = new Promise<void>((resolve) => {
    listHeld.release = resolve;
  });
  await page.route("**/api/v2/issues?*", async (route) => {
    await waiting;
    await route.continue();
  });

  // The supported same-browser account change: a second tab signs the other account in, which the
  // app broadcasts on the dispatch-sign-in channel; the first tab shares the new session cookie.
  const other = await sessionCookie("bob");
  await context.addCookies([other]);
  const second = await context.newPage();
  await turnOnIssuesAcross(second);

  // The first reader's rows are gone at once, while the first tab is still asking who is signed in.
  await expect(page.getByRole("row", { name: `${mine.key} Signed-in reader's issue` })).toHaveCount(
    0
  );
  await expect(page.getByRole("table", { name: "Issues across projects" })).toHaveCount(0);

  // A table comes back only once the new reader's own identity and list have arrived.
  listHeld.release();
  await expect(page.getByRole("table", { name: "Issues across projects" })).toBeVisible();
  await second.close();
});

// SLOW(>=2s): it seeds a project and signs out through the real app in a second tab.
test("a sign-out in another tab drops the Issues rows of the reader who left", async ({
  page,
  context,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  const mine = await createIssue({ project: "AA", title: "Signed-in reader's issue" });
  await turnOnIssuesAcross(page);
  await page.goto("/issues");
  await expect(
    page.getByRole("row", { name: `${mine.key} Signed-in reader's issue` })
  ).toBeVisible();

  const second = await context.newPage();
  await second.goto("/");
  await second.getByRole("button", { name: "Sign out" }).click();

  await expect(page.getByRole("row", { name: `${mine.key} Signed-in reader's issue` })).toHaveCount(
    0
  );
  await expect(page.getByRole("table", { name: "Issues across projects" })).toHaveCount(0);
  await second.close();
});

// SLOW(>=2s): it seeds a project and signs a second account in through the real app.
test("a refused list read after an account change leaves no row of the reader who left", async ({
  page,
  context,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  const mine = await createIssue({ project: "AA", title: "Signed-in reader's issue" });
  await turnOnIssuesAcross(page);
  await page.goto("/issues");
  await expect(
    page.getByRole("row", { name: `${mine.key} Signed-in reader's issue` })
  ).toBeVisible();

  // The read that follows the account change is late and then refused.
  await page.route("**/api/v2/issues?*", async (route) => {
    await new Promise((resolve) => setTimeout(resolve, 1_000));
    await route.fulfill({
      body: JSON.stringify({ code: "INTERNAL", error: "Read failed" }),
      contentType: "application/json",
      status: 500,
    });
  });

  const other = await sessionCookie("bob");
  await context.addCookies([other]);
  const second = await context.newPage();
  await turnOnIssuesAcross(second);

  await expect(page.getByText("Could not load open issues.")).toBeVisible();
  await expect(page.getByRole("row", { name: `${mine.key} Signed-in reader's issue` })).toHaveCount(
    0
  );
  await second.close();
});

function prioritiesEntry(page: Page) {
  return page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { name: /^Priorities/ });
}

// SLOW(>=2s): it seeds 101 issues so that the list holds more than one page.
test("returning to the Issues page reads one page, however deep the reader scrolled", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  for (let batch = 0; batch < 10; batch++) {
    await Promise.all(
      Array.from({ length: 10 }, (_, index) =>
        createIssue({ project: "AA", title: `Returnfixture${batch * 10 + index + 1}` })
      )
    );
  }
  const tail = await createIssue({ project: "AA", title: "Last ranked issue" });
  await turnOnIssuesAcross(page);
  const reads: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() === "GET" && url.pathname === "/api/v2/issues") {
      reads.push(url.searchParams.has("cursor") ? "next" : (url.searchParams.get("offset") ?? ""));
    }
  });
  const traffic = watchApiRequests(page);
  const firstPage = page.getByText("Showing 100 of 101 open issues in board order.", { exact: true });
  const twoPages = page.getByText("101 open issues in board order.", { exact: true });
  const lastRow = page.locator(`[data-issue-row="${tail.key}"]`);
  await page.goto("/issues");
  await expectQueriesSettled(page, traffic, () => expect(firstPage).toBeVisible());
  await page.getByRole("button", { name: "Show more", exact: true }).click();
  await expectQueriesSettled(page, traffic, () => expect(twoPages).toBeVisible());
  expect(reads).toEqual(["0", "next"]);

  reads.length = 0;
  await page.getByRole("link", { name: /^Priorities/ }).click();
  // The rail updates before the destination renders, so its selected entry alone does not prove the reader left.
  await expect(page).toHaveURL(/\/priorities$/);
  await expect(prioritiesEntry(page)).toHaveAttribute("aria-current", "page");
  await expect(page.getByRole("heading", { name: "Priorities", level: 1 })).toBeVisible();
  await page.goBack();
  await expect(page).toHaveURL(/\/issues$/);
  await expectQueriesSettled(page, traffic, () => expect(firstPage).toBeVisible());
  await expect(lastRow).toHaveCount(0);
  expect(reads).toEqual(["0"]);

  await page.getByRole("button", { name: "Show more", exact: true }).click();
  await expectQueriesSettled(page, traffic, () => expect(twoPages).toBeVisible());
  reads.length = 0;
  await page.getByRole("link", { name: /^Priorities/ }).click();
  await expect(prioritiesEntry(page)).toHaveAttribute("aria-current", "page");
  await expect(page.getByRole("heading", { name: "Priorities", level: 1 })).toBeVisible();
  await page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { name: /^Issues\b/ })
    .click();
  await expect(page).toHaveURL(/\/issues$/);
  await expectQueriesSettled(page, traffic, () => expect(firstPage).toBeVisible());
  await expect(lastRow).toHaveCount(0);
  expect(reads).toEqual(["0"]);

  await page.getByRole("button", { name: "Show more", exact: true }).click();
  await expectQueriesSettled(page, traffic, () => expect(twoPages).toBeVisible());
  reads.length = 0;
  await page.reload();
  await expectQueriesSettled(page, traffic, () => expect(firstPage).toBeVisible());
  await expect(lastRow).toHaveCount(0);
  expect(reads).toEqual(["0"]);
});
