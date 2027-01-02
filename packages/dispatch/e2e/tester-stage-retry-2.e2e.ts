/** @stack real the plan is stored in the server; the case gives its read no answer, then lets it answer. */
import type { Route } from "@playwright/test";

import { createIssue, createIssueArtifact, createProject } from "./api";
import { gotoIssue, issuePage, phase } from "./issue-page";
import { expect, type Page, test } from "./test";

const focusNow = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    const where = own.closest("[data-failed-read]") === null ? "" : "LINE ";
    return `${where}${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 50)}`;
  });

const WAYS = [
  ["by key", "key", undefined],
  ["by mouse", "mouse", undefined],
  ["by key, then Shift before the answer", "key", "Shift"],
  ["by key, then Shift+Tab before the answer", "key", "Shift+Tab"],
] as const;

for (const [words, way, then] of WAYS) {
  // SLOW(>=2s): a plan whose read fails is opened at an address it does not hold.
  test(`own stage retry ${words}: ${then === undefined ? "the line that says the block is gone has the focus" : "that line does not take the focus"}`, async ({ browser }) => {
    test.setTimeout(90_000);
    const seed = async () => {
      await createProject({ key: "CORE", name: "Core" });
      const { key } = await createIssue({ project: "CORE", spec: "The words.", title: "A plan that fails" });
      const plan = await createIssueArtifact(key, { content: ":::plan_task{#t1}\nDraw the bars\n:::\n", name: "plan.md" });
      return { key, plan: plan.artifact.id };
    };
    await phase(browser, seed, async (page, { key, plan }) => {
      const blocks = (url: URL) => url.pathname === `/api/v1/artifacts/${plan}/blocks` || (url.pathname === `/api/v2/artifacts/${plan}` && url.searchParams.getAll("include").includes("blocks"));
      const fail = (route: Route) => route.fulfill({ json: { code: "INTERNAL", error: "read unavailable" }, status: 500 });
      await page.route(blocks, fail);
      await gotoIssue(page, `/issues/${key}/plan#b-no-such-block`);
      const retry = issuePage(page).locator("[data-failed-read]").getByRole("button", { name: /^Retry(ing…)?$/u }).first();
      await expect(retry, "STEP the failed plan has a Retry").toBeVisible({ timeout: 20_000 });
      await page.waitForTimeout(600);
      const answer = Promise.withResolvers<void>();
      let asked = 0;
      await page.unroute(blocks, fail);
      await page.route(blocks, async (route) => {
        asked += 1;
        await answer.promise;
        await route.continue();
      });
      if (way === "key") {
        await retry.focus();
        await page.keyboard.press("Enter");
      } else await retry.click();
      await expect.poll(() => asked, { message: "STEP Retry asks the read again" }).toBeGreaterThan(0);
      await page.waitForTimeout(400);
      const held = await focusNow(page);
      if (then !== undefined) await page.keyboard.press(then);
      const put = await focusNow(page);
      answer.resolve();
      const seen: string[] = [];
      const until = Date.now() + 4000;
      while (Date.now() < until) {
        const now = await focusNow(page);
        if (seen.at(-1) !== now) seen.push(now);
        await page.waitForTimeout(16);
      }
      console.log(`STAGE ${words}: while out ${held} | put ${put} | then ${JSON.stringify(seen)}`);
      const line = issuePage(page).getByRole("heading", { name: "No row for this block" });
      await expect(line, "STEP the line that says the block is gone is drawn").toBeVisible();
      expect.soft(held, "the focus stays on Retry while its read is out").toContain("BUTTON Retrying…");
      expect.soft(seen.at(-1), "the focus is not left on the page body").not.toBe("BODY");
      if (then === undefined) await expect.soft(line).toBeFocused();
      else await expect.soft(line).not.toBeFocused();
      if (then === "Shift+Tab") expect.soft(seen.filter((each) => each !== put), "nothing moves the focus that the reader put").toEqual([]);
    });
  });
}
