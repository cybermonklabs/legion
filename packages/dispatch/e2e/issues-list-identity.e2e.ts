/** @stack real The Issues page holds to the signed-in reader, and loads nothing before its preview. */
import { createIssue, createProject, sessionCookie } from "./api";
import { expect, type Page, test } from "./test";
import { signIn } from "./users";

async function turnOnIssuesAcross(page: Page): Promise<void> {
  await page.goto("/settings");
  const preview = page.getByRole("region", { name: "Preview" });
  await preview.getByText("Issues across projects", { exact: true }).click();
  await expect(
    preview.getByRole("checkbox", { exact: true, name: "Issues across projects" })
  ).toBeChecked();
}

// SLOW(>=2s): it seeds a project and issues, then signs in twice in one tab.
test("an account change in one tab draws no row of the reader who left", async ({ page }) => {
  await createProject({ key: "AA", name: "Alpha" });
  const first = await createIssue({ project: "AA", title: "First on the board" });
  await turnOnIssuesAcross(page);
  await page.goto("/issues");
  await expect(page.getByRole("row", { name: `${first.key} First on the board` })).toBeVisible();

  const held = { release: () => {} };
  const waiting = new Promise<void>((resolve) => {
    held.release = resolve;
  });
  await page.route("**/api/v2/issues?*", async (route) => {
    await waiting;
    await route.continue();
  });
  const bob = await sessionCookie("bob");
  await page.context().addCookies([bob]);
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await page.getByRole("link", { name: /^Priorities/ }).click();
  await page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { name: /^Issues\b/ })
    .click();

  await expect(page.getByRole("row", { name: `${first.key} First on the board` })).toHaveCount(0);
  await expect(page.getByLabel("Loading open issues")).toBeVisible();
  held.release();
  await expect(page.getByRole("row", { name: `${first.key} First on the board` })).toBeVisible();
});

// SLOW(>=2s): it seeds 101 issues so that the list holds more than one page.
test("returning to the Issues page reads one page, however deep the reader scrolled", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  for (let batch = 0; batch < 10; batch++) {
    await Promise.all(
      Array.from({ length: 10 }, (_, index) =>
        createIssue({ project: "AA", title: `Ranked issue ${batch * 10 + index + 1}` })
      )
    );
  }
  await createIssue({ project: "AA", title: "Last ranked issue" });
  await turnOnIssuesAcross(page);
  const reads: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() === "GET" && url.pathname === "/api/v2/issues") {
      reads.push(url.searchParams.get("offset") ?? "");
    }
  });
  await page.goto("/issues");
  await expect(page.getByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
  await page.getByRole("button", { name: "Show more" }).click();
  await expect(page.getByText("101 open issues in board order.", { exact: true })).toBeVisible();
  expect(reads).toEqual(["0", "100"]);

  reads.length = 0;
  await page.getByRole("link", { name: /^Priorities/ }).click();
  await expect(page).toHaveURL(/\/priorities$/);
  await page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { name: /^Issues\b/ })
    .click();
  await expect(page.getByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
  await expect(page).toHaveURL(/\/issues$/);
  expect(reads).toEqual(["0"]);
});
