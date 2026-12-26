/** @stack real: synthetic PDF pages render with a selectable text layer. */
import { createIssue, createProject } from "./api";
import { filePage, uploadFixture } from "./file-kinds";
import { expect, test } from "./test";
import { withAlice } from "./users";

// Each engine has its own canvas and text-selection behavior.
// SLOW(>=2s): draws two PDF pages and selects text.
test("a PDF draws both pages and allows text selection @firefox @webkit", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Synthetic PDF" });
  const file = await uploadFixture(issue.key, "report.pdf");
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, file.slug));
    const view = page.getByRole("region", { name: "report.pdf version 1" });
    const box = view.locator("[data-pdf-pages]");
    const pages = box.locator("[data-pdf-page]");
    await expect(pages).toHaveCount(2);
    await expect(box).toHaveAttribute("data-file-view-drawn", "");
    const outer = await box.boundingBox();
    const first = await pages.nth(0).boundingBox();
    const second = await pages.nth(1).boundingBox();
    if (outer === null || first === null || second === null)
      throw new Error("PDF page geometry is unavailable");
    expect(Math.abs(first.width - outer.width)).toBeLessThanOrEqual(2);
    expect(Math.abs(second.width - outer.width)).toBeLessThanOrEqual(2);
    expect(second.y).toBeGreaterThanOrEqual(first.y + first.height);
    const firstText = pages
      .nth(0)
      .locator(".textLayer")
      .getByText("first page marker", { exact: true });
    const secondText = pages
      .nth(1)
      .locator(".textLayer")
      .getByText("second page marker", { exact: true });
    await expect(firstText).toBeVisible();
    await expect(secondText).toBeVisible();
    await firstText.click({ clickCount: 3 });
    await expect
      .poll(() => page.evaluate(() => window.getSelection()?.toString() ?? ""))
      .toContain("first page marker");
  });
});

// Each engine detects an unreadable PDF independently.
// SLOW(>=2s): opens and rejects the truncated synthetic PDF.
test("a truncated PDF shows the read error without a page @firefox @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Truncated synthetic PDF" });
  const file = await uploadFixture(issue.key, "truncated.pdf");
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, file.slug));
    const view = page.getByRole("region", { name: "truncated.pdf version 1" });
    await expect(
      view.getByText("Dispatch could not read this PDF.", { exact: true })
    ).toBeVisible();
    await expect(view.locator("[data-pdf-page]")).toHaveCount(0);
  });
});
