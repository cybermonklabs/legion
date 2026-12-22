import { join } from "node:path";
import { chromium, expect } from "@playwright/test";

// The daemon advances only after both mounted pages have observed each stage. Refetching by
// navigation would let this check pass even if a run notice reached only one issue.
async function observeComposition() {
  const [baseURL, parent, child, evidence, executablePath] = Bun.argv.slice(2);
  if (!baseURL || !parent || !child || !evidence || !executablePath) {
    throw new Error("expected Dispatch URL, parent, child, evidence directory and Chromium");
  }
  const browser = await chromium.launch({ executablePath, headless: true });
  try {
    const context = await browser.newContext({
      baseURL,
      extraHTTPHeaders: { "X-Dispatch-User": "step-records" },
      viewport: { width: 1500, height: 1000 },
    });
    const parentPage = await context.newPage();
    await parentPage.goto(`/issues/${parent}/steps`);
    const childLink = parentPage.getByRole("link", { exact: true, name: child });
    await expect(childLink).toHaveAttribute("href", `/issues/${child}/steps`, { timeout: 30_000 });
    const childPage = await context.newPage();
    await childPage.goto(parentPage.url());
    await childPage.getByRole("link", { exact: true, name: child }).click();
    await expect(childPage).toHaveURL(new RegExp(`/issues/${child}/steps$`));
    const pages = [
      ["parent", parentPage],
      ["child", childPage],
    ] as const;
    for (const [, page] of pages) {
      await expect(page.getByRole("tab", { name: "Steps" })).toHaveAttribute("aria-selected", "true");
    }
    await Bun.write(join(evidence, "browser-mounted"), "mounted\n");
    for (const stage of ["running", "failed", "retry", "pending", "verified"] as const) {
      const signal = Bun.file(join(evidence, `daemon-${stage}`));
      await expect.poll(() => signal.exists(), { timeout: 90_000 }).toBe(true);
      for (const [where, page] of pages) {
        await page.bringToFront();
        const table = page.getByRole("table", { name: "Steps of task work" });
        const rows = table.locator("tbody tr");
        const assertion = { timeout: 30_000 };
        await expect(table, `${where} page disagrees with canonical workflow at ${stage}`).toBeVisible(assertion);
        if (stage === "running") {
          await expect(rows.filter({ hasText: "implementer" }).first()).toContainText("running", assertion);
        } else {
          const tester = rows.filter({ has: page.getByRole("cell", { exact: true, name: "tester" }) });
          await expect(tester.first().getByRole("cell").nth(5)).toHaveText("1", assertion);
          await expect(tester.first().getByRole("cell").nth(8)).toHaveText("failed, returned to step 1", assertion);
          if (stage === "retry") {
            const implementer = rows.filter({ has: page.getByRole("cell", { exact: true, name: "implementer" }) });
            const replacement = implementer.nth(1);
            await expect(
              replacement.getByRole("cell").nth(5),
              `${where} page disagrees with canonical workflow at ${stage}`
            ).toHaveText("2", assertion);
            await expect(replacement.getByRole("cell").nth(8)).toHaveText("running", assertion);
          } else if (stage === "pending" || stage === "verified") {
            await expect(tester.nth(1).getByRole("cell").nth(5)).toHaveText("2", assertion);
            await expect(tester.nth(1).getByRole("cell").nth(8)).toHaveText("passed", assertion);
            if (stage === "pending") {
              await expect(page.getByText("Work ready · Verification pending", { exact: true })).toBeVisible(assertion);
            } else {
              await expect(page.getByText(/Verification pending/)).toHaveCount(0, assertion);
            }
          }
        }
        await page.screenshot({ path: join(evidence, `${where}-${stage}.png`), fullPage: true });
      }
      await Bun.write(join(evidence, `browser-${stage}`), `${stage}\n`);
    }
  } finally {
    await browser.close();
  }
}

if (import.meta.main) await observeComposition();
