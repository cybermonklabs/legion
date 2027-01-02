/** @stack real A review is kept through a reload, and Dispatch itself takes it or refuses it for the version it was made on. */
import type { Page } from "@playwright/test";

import { KEPT_SEND_RESUME_MS } from "../web/src/features/writes/write-storage";
import { createIssue, createProject, editArtifact, getArtifact, getAsk, requestApproval, withOpenedAsk } from "./api";
import { askControls } from "./inbox-pane";
import { keptWrites, pendingWrites } from "./keyed-writes";
import { expect, test } from "./test";
import { asUser } from "./users";

const agent = {
  actor: { id: "e2e-session", kind: "session", origin: { session_title: "architect" } },
  as: "agent",
} as const;

const said = (page: Page) =>
  page.evaluate(() => {
    const row = document.querySelector("[data-pending-write]");
    const retry = [...(row?.querySelectorAll("button") ?? [])].find((node) => node.textContent?.trim() === "Retry");
    return `ROW ${row?.textContent?.slice(0, 260)} RETRY HELD ${retry?.getAttribute("aria-disabled")}`;
  });

const KINDS = [
  { made: "Approve in the Inbox", recorded: "approved", code: "ASK_EDITED" },
  { made: "Request changes in the Inbox", recorded: "changes_requested", code: "ASK_EDITED" },
  { made: "Approve beside the title", recorded: "approved", code: "REVIEW_VERSION_MOVED" },
] as const;

for (const { made, recorded, code } of KINDS) {
  for (const edited of [false, true]) {
    // SLOW(>=2s): a review is kept through a reload, and in one row the document gets a newer version meanwhile.
    test(`own kept review: ${made}, a reload on Settings, ${edited ? "a newer version saved meanwhile" : "the document unchanged"}, and Retry there`, async ({ browser }) => {
      test.setTimeout(120_000);
      await createProject({ default_assignee: "alice", key: "KW", name: "Keyed writes" });
      const issue = await createIssue({ assignee: "alice", project: "KW", spec: "The plan.\n", title: "A kept review" });
      const spec = issue.primary_artifact_id;
      const { ask } = withOpenedAsk(await requestApproval(spec, {}, agent));
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        page.on("dialog", (dialog) => void dialog.accept());
        await page.setViewportSize({ height: 900, width: 1440 });
        const beside = made === "Approve beside the title";
        const path = beside ? `/api/v1/artifacts/${spec}/versions/1/reviews` : `/api/v1/asks/${ask.id}/answer`;
        let cut = true;
        let tried = 0;
        await page.route((url) => url.pathname === path, (route) => {
          if (route.request().method() !== "POST") return route.fallback();
          tried += 1;
          return cut ? route.abort("internetdisconnected") : route.fallback();
        });
        await page.clock.install();
        if (beside) {
          await page.goto(`/issues/${issue.key}`);
          await page.getByTestId("issue-header").getByRole("button", { exact: true, name: "Approve" }).click();
        } else {
          await page.goto("/");
          const card = await askControls(page, ask.id);
          await expect(card.getByRole("combobox", { name: "Version 1" })).toBeVisible();
          if (made === "Approve in the Inbox") await card.getByRole("button", { exact: true, name: "Approve" }).click();
          else {
            await card.getByRole("button", { exact: true, name: "Request changes" }).click();
            await card.getByRole("textbox", { exact: true, name: "Reason (required)" }).fill("Name the mirror.");
            await card.getByRole("button", { exact: true, name: "Send request for changes" }).click();
          }
        }
        await expect.poll(() => tried, { message: "STEP the review was tried" }).toBeGreaterThan(0);
        await expect.poll(() => keptWrites(page), { message: "STEP the review is kept" }).toBe(1);
        await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
        await page.getByRole("link", { exact: true, name: "Settings" }).click();
        const settings = page.getByRole("heading", { level: 1, name: "Settings" });
        await expect(settings).toBeVisible();
        if (edited) {
          await editArtifact(spec, { ops: [{ find: "plan", op: "replace", with: "second plan" }] }, agent);
          await expect.poll(async () => (await getArtifact(spec)).approval?.latest_version).toBe(2);
        }
        await page.reload();
        await expect(settings).toBeVisible();
        const retry = pendingWrites(page).locator("[data-pending-write]").getByRole("button", { exact: true, name: "Retry" });
        await expect(retry, "STEP Pending changes offers Retry").toBeVisible();
        const before = tried;
        cut = false;
        const answered = page.waitForResponse((response) => response.request().method() === "POST" && new URL(response.url()).pathname === path, { timeout: 15_000 }).catch(() => null);
        await retry.focus();
        await page.keyboard.press("Enter");
        const answer = await answered;
        console.log("ANSWER", answer?.status() ?? "none", "TRIED", tried - before, await said(page));
        expect(answer, "STEP Retry sends the review").not.toBeNull();
        if (edited) {
          expect(answer?.status()).toBe(409);
          expect(await answer?.json()).toMatchObject({ code });
          await page.waitForTimeout(2_000);
          console.log("REFUSED", await said(page), "FOCUS", await page.evaluate(() => `${document.activeElement?.tagName} ${document.activeElement?.textContent?.trim().slice(0, 40)}`));
          expect((await getArtifact(spec)).approval, "STEP nothing is recorded").toMatchObject({ latest_version: 2, state: "awaiting" });
          expect((await getAsk(ask.id)).ask.state, "STEP the request is open").toBe("open");
          await expect(pendingWrites(page).locator("[data-pending-write]"), "STEP the page says that it was not saved").toContainText(/Not saved|not saved|Nothing was/u);
        } else {
          expect(answer?.ok()).toBe(true);
          await expect.poll(async () => (await getArtifact(spec)).approval).toMatchObject({ state: recorded });
          await expect(pendingWrites(page), "STEP nothing is pending").toHaveCount(0);
        }
        expect(tried - before, "STEP Retry sends once").toBe(1);
      } finally {
        await alice.close();
      }
    });
  }
}
