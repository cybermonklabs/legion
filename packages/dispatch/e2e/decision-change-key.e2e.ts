/** @stack real
 * Dispatch serves an issue whose decisions wait for review, and a real browser opens a Change on
 * one in the new issue page's Decisions view: Ctrl+Enter in its Your change box sends the change,
 * as its Send change button does, the key every Dispatch text box sends on
 * (`web/src/hooks/submitOnModifiedEnter.ts`). An empty box refuses Send change in place, and a
 * kept Change holds its Discard, and Shift+K from there, while Dispatch answers its Send. */
import type { Route } from "@playwright/test";

import { DECISION_ACT_WORDS } from "../web/src/features/decision-card/decision-card-words";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { KEPT_SEND_RESUME_MS } from "../web/src/features/writes/write-storage";
import { DISCARD_LABEL } from "../web/src/features/writes/write-words";
import { listComments } from "./api";
import { afterPress, holdRequests, untilRoutesSeeRequests } from "./held-press";
import { seedReviewList } from "./issue-layout-seed";
import { phase } from "./issue-page";
import { DESKTOP, nodeRow } from "./issue-page-g";
import { openPreset } from "./issue-page-i";
import { decisionsPartRows } from "./issue-page-q";
import { keptAges } from "./keyed-writes";
import { expect, test } from "./test";

// SLOW(>=2s): Seeds an issue whose decisions wait for review, opens a Change on one and sends it by its key, then waits for the server's comment and the redrawn list.
test("Ctrl+Enter in a decision's Your change box sends the change, as Send change does", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedReviewList, async (page, seeded) => {
    const changed = blockNodeId(seeded.specSlug, seeded.tiedNewer);
    const words = "Tie it to the first statement instead.";
    await page.setViewportSize(DESKTOP);
    await openPreset(page, seeded.key, "decisions");
    await expect
      .poll(() => decisionsPartRows(page, "review"), {
        message: "the decision waits for review before the Change",
      })
      .toContain(changed);
    const row = nodeRow(page, changed).first();
    await row.locator('button[data-row-action="change"]').click();
    const field = row.getByLabel(CONTROL_LABELS.your_change);
    await field.fill(words);
    await field.press("ControlOrMeta+Enter");
    await expect
      .poll(async () => (await listComments(seeded.key)).some((one) => one.body === words), {
        message: "Ctrl+Enter in the Your change box sent the change",
      })
      .toBe(true);
    await expect
      .poll(() => decisionsPartRows(page, "review"), {
        message: "the changed decision left the review list",
      })
      .not.toContain(changed);
  });
});

// SLOW(>=2s): an issue whose decisions wait for review seeded, then a load of each view that draws the Change.
test("Cancel in a decision's Your change box pressed by key gives the focus back to Change", async ({
  browser,
}) => {
  await phase(browser, seedReviewList, async (page, seeded) => {
    await page.setViewportSize(DESKTOP);
    for (const view of ["decisions", "conversation"] as const) {
      await openPreset(page, seeded.key, view);
      const row = nodeRow(page, blockNodeId(seeded.specSlug, seeded.tiedNewer)).first();
      await row.focus();
      const change = row.locator("button[data-row-action=change]");
      await change.press("Enter");
      const field = row.getByLabel(CONTROL_LABELS.your_change);
      await expect(field, `${view}: Change opens its box`).toBeFocused();
      await row.getByRole("button", { exact: true, name: CONTROL_LABELS.cancel }).press("Enter");
      await expect(field, `${view}: Cancel closes the box`).toHaveCount(0);
      await afterPress(page);
      await expect(change, `${view}: Change has the focus again`).toBeFocused();
    }
  });
});

// SLOW(>=2s): Seeds an issue whose decisions wait for review, then opens a Change on one and sends it once its box holds words.
test("Tab passes Send change of an empty Your change box, whose press says why it sends nothing", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedReviewList, async (page, seeded) => {
    await page.setViewportSize(DESKTOP);
    await openPreset(page, seeded.key, "decisions");
    const row = nodeRow(page, blockNodeId(seeded.specSlug, seeded.tiedNewer)).first();
    const posts = await holdRequests(
      page,
      "POST",
      new RegExp(`/api/v1/issues/${seeded.key}/comments$`)
    );
    try {
      await row.locator('button[data-row-action="change"]').click();
      const field = row.getByLabel(CONTROL_LABELS.your_change);
      await expect(field).toBeFocused();
      const send = row.getByRole("button", { exact: true, name: CONTROL_LABELS.send_change });
      await expect(send).toHaveAccessibleDescription(DECISION_ACT_WORDS.change_blank);
      await page.keyboard.press("Tab");
      await expect(
        row.getByRole("button", { exact: true, name: CONTROL_LABELS.cancel }),
        "Tab stops at Send change while its box is blank"
      ).toBeFocused();
      await send.click({ force: true });
      await page.keyboard.press("Enter");
      await afterPress(page);
      await expect(send, "a refused press drops the focus").toBeFocused();
      expect(posts.count(), "a refused press sends a comment").toBe(0);
      await field.fill("Tie it to the first statement instead.");
      await expect(send).toHaveAccessibleDescription("");
      await page.keyboard.press("Tab");
      await expect(send, "Tab passes Send change once its box holds words").toBeFocused();
      await page.keyboard.press("Enter");
      await expect.poll(posts.count).toBe(1);
    } finally {
      await posts.release();
    }
  });
});

// SLOW(>=2s): Seeds an issue whose decisions wait for review, loses a Change's send, loads the page again and sends the kept Change.
test("Discard of a kept Change is held, and keeps the focus, while Dispatch reads for its Send", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedReviewList, async (page, seeded) => {
    await page.clock.install();
    await page.setViewportSize(DESKTOP);
    await openPreset(page, seeded.key, "decisions");
    const row = nodeRow(page, blockNodeId(seeded.specSlug, seeded.tiedNewer)).first();
    const comments = new RegExp(`/api/v1/issues/${seeded.key}/comments$`);
    let attempts = 0;
    const disconnected = async (route: Route) => {
      if (route.request().method() !== "POST") return route.fallback();
      attempts += 1;
      await route.abort("internetdisconnected");
    };
    await page.route(comments, disconnected);
    await untilRoutesSeeRequests(page);
    page.on("dialog", (dialog) => void dialog.accept());
    await row.locator('button[data-row-action="change"]').click();
    await row.getByLabel(CONTROL_LABELS.your_change).fill("Tie it to the first statement.");
    await row.getByRole("button", { exact: true, name: CONTROL_LABELS.send_change }).press("Enter");
    await expect.poll(() => attempts).toBeGreaterThan(0);
    await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
    await expect.poll(() => keptAges(page)).toEqual([{ age: expect.any(Number), status: "late" }]);
    await page.reload();
    const send = row.getByRole("button", { exact: true, name: CONTROL_LABELS.send_change });
    const discard = row.getByRole("button", { exact: true, name: DISCARD_LABEL });
    await expect(discard).toBeVisible();
    await page.unroute(comments, disconnected);

    const keeps: string[] = [];
    page.on("request", (request) => {
      if (/\/blocks\/[^/]+\/keep$/.test(new URL(request.url()).pathname)) keeps.push(request.url());
    });
    const read = await holdRequests(page, "GET", /\/api\/v1\/artifacts\/[^/]+\/text$/);
    try {
      await send.press("Enter");
      await expect.poll(read.count).toBeGreaterThan(0);
      await page.keyboard.press("Shift+K");
      await afterPress(page);
      expect(keeps, "Shift+K on the held Send change keeps the decision").toEqual([]);
      await page.keyboard.press("Tab");
      await expect(discard, "Tab passes Discard by while the Send is out").toBeFocused();
      await page.keyboard.press("Enter");
      await afterPress(page);
      await expect(discard, "a press of the held Discard takes the kept Change away").toBeFocused();
      await expect(discard).toHaveAttribute("aria-disabled", "true");
      await page.keyboard.press("Shift+K");
      await afterPress(page);
      expect(keeps, "Shift+K on the held Discard keeps the decision").toEqual([]);
    } finally {
      await read.release();
    }
    await expect
      .poll(async () => (await listComments(seeded.key)).map((one) => one.body))
      .toContain("Tie it to the first statement.");
    await expect(discard).toHaveCount(0);
    await expect
      .poll(() => page.evaluate(() => document.activeElement !== document.body), {
        message: "the focus is lost as the sent Change takes its Discard away",
      })
      .toBe(true);
  });
});
