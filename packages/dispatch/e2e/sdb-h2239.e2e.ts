/** @stack real throwaway probe: what the phone's Details holds in History when the comments read fails. Never merged. */
import { gotoIssue, openDetails, phase, viewportAt } from "./issue-page";
import { seedDetailsIssue } from "./issue-page-h";
import { test } from "./test";

test("sdb the phone's History when the comments read fails @phone-only", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { two } = seeded.keys;
    const hits: string[] = [];
    page.on("request", (request) => {
      if (request.url().includes("/comments")) hits.push(`${request.method()} ${request.url()}`);
    });
    await page.route(`**/api/v1/issues/${two}/comments`, async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      return route.fulfill({ json: { code: "INTERNAL", error: "no answer" }, status: 500 });
    });
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${two}/conversation`);
    await openDetails(page);
    for (const wait of [1_000, 5_000, 10_000]) {
      await page.waitForTimeout(wait);
      const read = await page.evaluate(() => {
        const dialogs = [...document.querySelectorAll<HTMLElement>('[role="dialog"]')].map((dialog) => ({
          histories: dialog.querySelectorAll('[data-testid="issue-history"]').length,
          label: dialog.getAttribute("aria-label") ?? dialog.getAttribute("aria-labelledby"),
          text: (dialog.querySelector('[data-testid="issue-history"]')?.textContent ?? "").slice(0, 400),
        }));
        const everywhere = [...document.querySelectorAll<HTMLElement>('[data-testid="issue-history"]')].map(
          (history) => ({
            inDialog: history.closest('[role="dialog"]') !== null,
            visible: history.checkVisibility({ visibilityProperty: true }),
          })
        );
        return { dialogs, everywhere, alerts: [...document.querySelectorAll('[role="alert"]')].map((alert) => (alert.textContent ?? "").slice(0, 80)) };
      });
      console.log(`SDB-H2239 after ${wait} ${JSON.stringify(read)}`);
    }
    console.log(`SDB-H2239 hits ${JSON.stringify(hits.slice(0, 12))}`);
  });
});
