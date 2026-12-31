/** @stack real quick meant presses on neighbouring rows of the pending changes. */
import type { Locator, Page } from "@playwright/test";

import { KEPT_SEND_RESUME_MS } from "../web/src/features/writes/write-storage";
import { createAsk, createIssue, createProject, getAsk } from "./api";
import { keptWrites, pendingWrites } from "./keyed-writes";
import { asSession } from "./inbox-threads";
import { expect, test } from "./test";

async function centre(control: Locator) {
  await expect(control).toBeVisible();
  const box = await control.boundingBox();
  if (box === null) throw new Error("no box");
  return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
}

const apart = (a: { x: number; y: number }, b: { x: number; y: number }) =>
  Math.round(Math.hypot(a.x - b.x, a.y - b.y));

test.use({ hasTouch: true });

for (const [device, size] of [
  ["mouse", { width: 1280, height: 900 }],
  ["finger", { width: 390, height: 844 }],
] as const) {
  for (const control of ["Retry", "Discard"] as const) {
    for (const wait of [300, 700, 1_200]) {
      test(`${device}: ${control} on one row, then on the next after ${wait} ms`, async ({ page }) => {
        await createProject({ default_assignee: "alice", key: "NEAR", name: "Near" });
        const issue = await createIssue({ project: "NEAR", title: "Three answers" });
        const ids: string[] = [];
        for (const word of ["first", "second", "third"]) {
          const { id } = await createAsk(
            issue.key,
            { options: [{ label: "Ship" }, { label: "Hold" }], question: `Ship the ${word}?` },
            asSession()
          );
          ids.push(id);
        }
        page.on("dialog", (dialog) => void dialog.accept());
        await page.setViewportSize({ width: 1280, height: 900 });
        let blocked = true;
        await page.route("**/api/v1/asks/*/answer", async (route) =>
          blocked && route.request().method() === "POST"
            ? route.abort("internetdisconnected")
            : route.fallback()
        );
        await page.clock.install();
        await page.goto(`/issues/${issue.key}/conversation`);
        for (const id of ids) {
          const card = page.getByRole("region", { name: "Conversation" }).getByTestId(`ask-${id}`);
          await card.getByRole("radio", { name: "Ship" }).check();
          await card.getByRole("button", { exact: true, name: "Answer" }).click();
        }
        await expect.poll(() => keptWrites(page)).toBe(3);
        await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
        await page.getByRole("link", { exact: true, name: "Settings" }).click();
        const settings = page.getByRole("heading", { level: 1, name: "Settings" });
        await expect(settings).toBeVisible();
        await page.reload();
        await expect(settings).toBeVisible();
        await page.setViewportSize(size);
        const rows = pendingWrites(page).locator("[data-pending-write]");
        await expect(rows).toHaveCount(3);
        const of = (row: Locator, name: string) => row.getByRole("button", { exact: true, name });
        const spots = {
          retry: await centre(of(rows.nth(0), "Retry")),
          discard: await centre(of(rows.nth(0), "Discard")),
          nextRetry: await centre(of(rows.nth(1), "Retry")),
        };
        const labels = await rows.evaluateAll((all) => all.map((row) => row.textContent ?? ""));
        blocked = false;
        await page.waitForTimeout(1_200);
        const press = async (target: Locator, on: Page) => {
          const { x, y } = await centre(target);
          if (device === "mouse") await on.mouse.click(x, y);
          else await on.touchscreen.tap(x, y);
          return { x, y };
        };
        const second = rows.filter({ hasText: "second?" });
        const first = await press(of(rows.filter({ hasText: "first?" }), control), page);
        await page.waitForTimeout(wait);
        const next = await press(of(second, control), page);
        await page.waitForTimeout(1_500);
        const states = await Promise.all(ids.map(async (id) => (await getAsk(id)).ask.state));
        console.log(
          `READBACK ${JSON.stringify({
            case: test.info().title,
            retryToDiscardPx: apart(spots.retry, spots.discard),
            rowToRowPx: apart(spots.retry, spots.nextRetry),
            betweenThePressesPx: apart(first, next),
            states,
            left: (await rows.evaluateAll((all) => all.map((row) => row.textContent ?? ""))).map(
              (text) => /first|second|third/.exec(text)?.[0]
            ),
            order: labels.map((text) => /first|second|third/.exec(text)?.[0]),
          })}`
        );
      });
    }
  }
}
