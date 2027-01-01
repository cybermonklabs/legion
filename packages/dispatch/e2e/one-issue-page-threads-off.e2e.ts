/** @stack real the threads, issues and recent items the server seeded, and the reads today's page
 *  sends for a /threads address */
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { createIssue } from "./api";
import { viewportAt } from "./issue-page";
import { READER, seedThreads, threadsPath } from "./issue-page-threads";
import { expect, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

const DESKTOP_WIDTH = 1440;

// SLOW(>=2s): the whole seed and one more issue opened on today's page, then two loads of
// /threads addresses and one of the Dashboard, each read until it settles.
test("with the setting off, today's page draws for /threads what main draws", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const seed = await seedThreads();
  const earlier = await createIssue({ project: seed.project, title: "An issue opened before" });
  const context = await asUser(browser, READER);
  try {
    const first = await context.newPage();
    await first.setViewportSize(viewportAt(DESKTOP_WIDTH));
    const firstTraffic = watchApiRequests(first);
    await first.goto(`/issues/${earlier.key}`);
    await expectQueriesSettled(first, firstTraffic, () =>
      expect(
        first.getByTestId("margin-sheet"),
        "the earlier issue's page draws no review column"
      ).toBeVisible()
    );
    await first.close();
    for (const path of [threadsPath(seed.key), threadsPath(seed.key, seed.messages.first)]) {
      const page = await context.newPage();
      await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
      const traffic = watchApiRequests(page);
      const margin = page.getByTestId("margin-sheet");
      const bar = page.getByRole("dialog", { name: "Search" });
      const recent = bar.getByRole("group", { name: "Recent" });
      await page.goto(path);
      await expect(
        page.getByRole("heading", { level: 1 }),
        `today's page draws for ${path} other than main's page not found`
      ).toHaveText("Page not found");
      await expect(page.locator("[data-issue-page]"), `${path} draws the new page`).toHaveCount(0);
      await expectQueriesSettled(page, traffic, () =>
        expect(page.getByRole("heading", { level: 1 })).toHaveText("Page not found")
      );
      await expect(
        margin,
        "the shell draws the margin column beside the not-found page of a /threads address"
      ).toHaveCount(0);
      await page.keyboard.press("Control+k");
      await expect(
        recent.getByRole("option", { name: new RegExp(`^${earlier.key}(?:\\s|$)`) }),
        `the bar over ${path} lists no earlier recent item`
      ).toHaveCount(1);
      await expect(
        recent.getByRole("option", { name: new RegExp(`^${seed.key}(?:\\s|$)`) }),
        `${path} adds ${seed.key} to Recents`
      ).toHaveCount(0);
      await expect(
        bar.getByTestId("search-scope"),
        `the search bar opened over ${path} acts on an issue`
      ).toHaveCount(0);
      await page.keyboard.press("Escape");
      await expect(bar, "Escape leaves the search bar open").toHaveCount(0);
      await page.close();
    }

    const page = await context.newPage();
    await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
    await page.goto(`/issues/${seed.key}/dashboard`);
    const panel = page.locator("#issue-dashboard-panel");
    await expect(panel, "today's page draws no Dashboard panel").toBeVisible();
    const waiting = panel.getByRole("region", { exact: true, name: "Waiting on you" });
    await expect(waiting).toBeVisible();
    const next = waiting.getByRole("button", { name: /^Show the next five/ });
    while ((await next.count()) > 0) {
      await next.click();
    }
    for (const [id, kind] of [
      [seed.messages.first, "message"],
      [seed.comments.remark, "comment"],
    ] as const) {
      const address = buildIssuePath({ id, key: seed.key, kind });
      await expect(
        waiting.getByTestId(`dashboard-item-thread-${id}`).locator(`a[href$="${address}"]`),
        `today's Dashboard does not link ${id} to its own address`
      ).not.toHaveCount(0);
    }
    await expect(
      panel.locator('a[href*="/threads/"]'),
      "today's Dashboard links to /threads/"
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});
