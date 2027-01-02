/** @stack real The case answers the first review as Dispatch does for a newer version and refuses one other write; Dispatch records the later review. */
import type { Page } from "@playwright/test";

import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { createIssue, createProject, getArtifact, patchIssue, requestApproval } from "./api";
import { listTrigger, pickFromList } from "./filters";
import { afterPress } from "./held-press";
import { pendingWrites } from "./keyed-writes";
import { refuseStartNext } from "./foot-floats";
import { expect, test } from "./test";
import { asUser } from "./users";

const queued = async (title: string) => patchIssue((await createIssue({ project: "KW", title })).key, { labels: ["legion"], status: "todo" });

const agent = { actor: { id: "e2e-review-agent", kind: "session" as const }, as: "agent" as const };
const REASON = "Name the rollback step.";
const focusOf = (page: Page) =>
  page.evaluate(() => {
    const node = document.activeElement;
    if (node === null || node === document.body) return "BODY";
    const row = node.closest("[data-pending-write]");
    return `${node.tagName} ${node.getAttribute("aria-label") ?? node.id ?? ""} ${node.textContent?.trim().slice(0, 40)}${row === null ? "" : ` IN ROW ${row.getAttribute("data-pending-write")}`}`;
  });

for (const { click, press } of [{ click: true, press: "Retry" }, { click: true, press: "Discard" }, { click: false, press: "Retry" }] as const) {
  // SLOW(>=2s): three page loads and a review that is held while the reader moves on.
  test(`own Pending changes: ${click ? "a click on Copy your text in one row, then Tab" : "Tab alone"} to ${press} of another row, the first row goes by itself, and Enter on ${press}`, async ({ browser }) => {
    test.setTimeout(180_000);
    await createProject({ key: "KW", name: "Keyed writes" });
    await queued("First in the queue");
      const child = await queued("A write to refuse");
    const issue = await createIssue({ project: "KW", spec: "The plan.\n", title: "Hang the lanterns" });
    const spec = issue.primary_artifact_id;
    await requestApproval(spec, {}, agent);
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 800, width: 1280 });
      let refuse = true;
      await page.route((url) => new RegExp(`^/api/v\\d+/issues/${child.key}$`, "u").test(url.pathname), (route) =>
        refuse && route.request().method() === "PATCH" ? route.fulfill({ json: { code: "FORBIDDEN", error: "Move refused" }, status: 403 }) : route.fallback());
      let open: () => void = () => {};
      const gate = new Promise<void>((resolve) => { open = resolve; });
      let reviews = 0;
      await page.route((url) => url.pathname.startsWith(`/api/v1/artifacts/${spec}/`) && url.pathname.endsWith("/reviews"), async (route) => {
        if (route.request().method() !== "POST") return route.fallback();
        reviews += 1;
        if (reviews === 1) return route.fulfill({ json: { code: "REVIEW_VERSION_MOVED", error: "A newer version of the document was saved." }, status: 409 });
        await gate;
        return route.fallback();
      });

      await page.goto("/projects/KW/issues");
      await refuseStartNext(page, child.key);
      const rows = pendingWrites(page).locator("[data-pending-write]");
      await expect(rows, "STEP the other write is refused").toHaveCount(1);
      const otherId = await rows.first().getAttribute("data-pending-write");

      await page.goto(`/issues/${issue.key}`);
      const title = page.getByTestId("issue-header");
      await title.getByRole("button", { exact: true, name: "Request changes" }).click();
      const dialog = page.getByRole("dialog", { name: "Request changes" });
      await dialog.getByRole("textbox", { name: "Reason" }).pressSequentially(REASON);
      await dialog.getByRole("button", { exact: true, name: "Request changes" }).click();
      await expect.poll(() => reviews).toBe(1);
      await expect(dialog.getByRole("alert"), "STEP the review is refused").toBeVisible();
      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
      await page.waitForTimeout(1_200);
      const approve = title.getByRole("button", { name: /^Approve/u });
      await expect(approve).not.toHaveAttribute("aria-disabled", "true");
      await approve.click();
      await expect.poll(() => reviews, { message: "STEP the later review is out" }).toBe(2);
      await page.getByRole("navigation").getByRole("link", { name: /^Inbox/u }).first().click();
      await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();

      const first = rows.filter({ hasText: REASON });
      await expect(first, "STEP Pending changes keeps the words of the refused review").toHaveCount(1);
      const id = await first.getAttribute("data-pending-write");
      console.log("ROWS", JSON.stringify(await rows.evaluateAll((all) => all.map((row) => `${row.getAttribute("data-pending-write")} ${row.textContent?.slice(0, 90)}`))));
      const copy = first.getByRole("button", { name: /^(?:Copy|Copied)/u });
      const other = page.locator(`[data-pending-write="${otherId}"]`).getByRole("button", { exact: true, name: press });
      if (click) await copy.click();
      else await copy.focus();
      const key = await page.evaluate(([a, b]) => {
        const at = (value: string | null) => document.querySelector(`[data-pending-write="${value}"]`);
        const [from, to] = [at(a ?? null), at(b ?? null)];
        return from !== null && to !== null && (from.compareDocumentPosition(to) & Node.DOCUMENT_POSITION_PRECEDING) !== 0 ? "Shift+Tab" : "Tab";
      }, [id, otherId] as const);
      for (let step = 0; step < 8 && !(await other.evaluate((node) => node === document.activeElement)); step += 1) {
        await page.keyboard.press(key);
        expect(await focusOf(page), "STEP Tab stays in Pending changes").toContain("IN ROW");
      }
      await expect(other, "STEP the focus is on that control of the other row").toBeFocused();
      open();
      await expect(rows, "STEP the first row goes by itself").toHaveCount(1, { timeout: 30_000 });
      await expect.poll(async () => (await getArtifact(spec)).approval?.state).toBe("approved");
      await afterPress(page);
      console.log("THE ROW IS GONE", await focusOf(page));
      await expect(other, "STEP the focus stays there").toBeFocused();
      await page.waitForTimeout(1_200);
      refuse = false;
      await page.keyboard.press("Enter");
      await expect(pendingWrites(page), "STEP nothing is pending").toHaveCount(0, { timeout: 30_000 });
      await afterPress(page);
      await page.waitForTimeout(500);
      console.log(`AFTER ${press}`, await focusOf(page));
      expect(await focusOf(page), "STEP the focus is on a control that stays").not.toBe("BODY");
    } finally {
      await alice.close();
    }
  });
}

for (const press of ["Retry", "Discard"] as const) {
  // SLOW(>=2s): two page loads, and a write that is past its deadline on the page's clock.
  test(`own Pending changes: a click on Stop trying in one row, then Tab to ${press} of another row, the first write ends by itself, and Enter on ${press}`, async ({ browser }) => {
    test.setTimeout(180_000);
    await createProject({ key: "KW", name: "Keyed writes" });
    await queued("First in the queue");
      const child = await queued("A write to refuse");
    const issue = await createIssue({ project: "KW", title: "A late status" });
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 800, width: 1280 });
      const patch = (key: string) => (url: URL) => new RegExp(`^/api/v\\d+/issues/${key}$`, "u").test(url.pathname);
      let refuse = true;
      await page.route(patch(child.key), (route) =>
        refuse && route.request().method() === "PATCH" ? route.fulfill({ json: { code: "FORBIDDEN", error: "Move refused" }, status: 403 }) : route.fallback());
      let open: () => void = () => {};
      const gate = new Promise<void>((resolve) => { open = resolve; });
      const at = { hold: false, held: 0, tried: 0 };
      await page.route(patch(issue.key), async (route) => {
        if (route.request().method() !== "PATCH") return route.fallback();
        at.tried += 1;
        if (at.hold) {
          at.held += 1;
          await gate;
        }
        return route.fulfill({ headers: { "Retry-After": "1" }, json: { code: "BUSY", error: "Dispatch is busy." }, status: 503 });
      });
      await page.goto("/projects/KW/issues");
      await refuseStartNext(page, child.key);
      const rows = pendingWrites(page).locator("[data-pending-write]");
      await expect(rows, "STEP the other write is refused").toHaveCount(1);
      const otherId = await rows.first().getAttribute("data-pending-write");

      await page.clock.install();
      await page.goto(`/issues/${issue.key}`);
      await pickFromList(listTrigger(page.getByTestId("issue-header"), "Status"), "Todo");
      await expect.poll(() => at.tried, { message: "STEP the status change was tried" }).toBeGreaterThan(0);
      at.hold = true;
      await page.clock.fastForward(SEND_DEADLINE_MS + 1);
      const first = rows.filter({ hasText: `${issue.key} set to Todo` });
      const stop = first.getByRole("button", { exact: true, name: "Stop trying" });
      await expect(stop, "STEP the late write offers Stop trying").toBeVisible();
      await expect.poll(() => at.held, { message: "STEP one more attempt is out" }).toBeGreaterThan(0);
      const id = await first.getAttribute("data-pending-write");
      const other = page.locator(`[data-pending-write="${otherId}"]`).getByRole("button", { exact: true, name: press });
      await stop.click();
      await afterPress(page);
      console.log("STOP CLICKED", await focusOf(page), JSON.stringify(await rows.allTextContents()));
      const key = await page.evaluate(([a, b]) => {
        const node = (value: string | null) => document.querySelector(`[data-pending-write="${value}"]`);
        const [from, to] = [node(a ?? null), node(b ?? null)];
        return from !== null && to !== null && (from.compareDocumentPosition(to) & Node.DOCUMENT_POSITION_PRECEDING) !== 0 ? "Shift+Tab" : "Tab";
      }, [id, otherId] as const);
      for (let step = 0; step < 8 && !(await other.evaluate((node) => node === document.activeElement)); step += 1) {
        await page.keyboard.press(key);
        expect(await focusOf(page), "STEP Tab stays in Pending changes").toContain("IN ROW");
      }
      await expect(other, "STEP the focus is on that control of the other row").toBeFocused();
      open();
      const retry = page.locator(`[data-pending-write="${id}"]`).getByRole("button", { exact: true, name: "Retry" });
      await expect(retry, "STEP the first write ends by itself and offers Retry").toBeVisible({ timeout: 30_000 });
      await afterPress(page);
      console.log("THE FIRST WRITE ENDED", await focusOf(page));
      await expect(other, "STEP the focus stays there").toBeFocused();
      await page.waitForTimeout(1_200);
      refuse = false;
      await page.keyboard.press("Enter");
      await expect(rows, "STEP the other row goes").toHaveCount(1, { timeout: 30_000 });
      await afterPress(page);
      await page.waitForTimeout(500);
      console.log(`AFTER ${press}`, await focusOf(page));
      expect(await focusOf(page), "STEP the focus is not on the page body").not.toBe("BODY");
      await expect(retry, "STEP the focus is on Retry of the first row").toBeFocused();
    } finally {
      await alice.close();
    }
  });
}
