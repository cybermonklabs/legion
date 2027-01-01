import type { PageOfDashboardBuildV2 } from "@legion/contracts/dispatch-api-v2";

import { createIssue, createProject, patchIssue } from "./api";
import { pendingWrites } from "./keyed-writes";
import { expect, type Locator, type Page } from "./test";

export function updateBanner(page: Page): Locator {
  return page.getByRole("status", { name: "A new version is available" });
}

export async function serveNextBuild(page: Page): Promise<void> {
  await page.route("**/api/v2/dashboard-builds", (route) =>
    route.fulfill({
      json: {
        items: [{ entry: "/assets/index-next.js", serving: true }],
        limit: 50,
        offset: 0,
        total: 1,
      } satisfies PageOfDashboardBuildV2,
    })
  );
}

export async function refuseChanges(page: Page, refusedKey: string): Promise<void> {
  await page.route(`**/api/v1/issues/${refusedKey}`, async (route) => {
    if (route.request().method() === "PATCH")
      await route.fulfill({ status: 403, json: { error: "Move refused" } });
    else await route.continue();
  });
}

export async function routeFloats(page: Page, refusedKey: string): Promise<void> {
  await refuseChanges(page, refusedKey);
  await serveNextBuild(page);
}

export async function refuseStartNext(page: Page, refusedKey: string): Promise<void> {
  const mark = page.getByRole("checkbox", { name: `Select ${refusedKey}`, exact: true });
  await mark.check();
  await page
    .getByRole("toolbar", { name: "Selected issues" })
    .getByRole("button", { name: "Start next" })
    .click({ timeout: 5_000 });
  await expect(pendingWrites(page)).toContainText(refusedKey);
  const interrupted = page.getByRole("region", { name: "Interrupted table action" });
  await interrupted.getByRole("button", { name: "Dismiss" }).click({ timeout: 5_000 });
  await expect(interrupted).toHaveCount(0);
}

export async function openWithFloats(page: Page, refusedKey: string, path: string): Promise<void> {
  await page.goto("/projects/CORE/issues");
  await refuseStartNext(page, refusedKey);
  await reloadWithBanner(page, refusedKey, path);
}

export async function reloadWithBanner(
  page: Page,
  refusedKey: string,
  path: string
): Promise<void> {
  await page.goto(path);
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(updateBanner(page)).toBeVisible();
  await expect(pendingWrites(page)).toContainText(refusedKey);
}

export async function dismissBanner(page: Page): Promise<void> {
  const banner = updateBanner(page);
  await banner.getByRole("button", { name: "Dismiss update notice" }).click({ timeout: 5_000 });
  await expect(banner).toHaveCount(0);
}

export async function discardPending(page: Page): Promise<void> {
  const pending = pendingWrites(page);
  await pending.getByRole("button", { name: "Discard", exact: true }).click({ timeout: 5_000 });
  await expect(pending).toHaveCount(0);
}

export function queueIssue(key: string) {
  return patchIssue(key, { labels: ["legion"], status: "todo" });
}

export async function seedQueued(project: string, title: string) {
  return queueIssue((await createIssue({ project, title })).key);
}

export async function seedRefusedMove() {
  await createProject({ key: "CORE", name: "Core" });
  await seedQueued("CORE", "First in the queue");
  return seedQueued("CORE", "Refused move");
}

export async function seedRefusedMoves(count: number) {
  await createProject({ key: "CORE", name: "Core" });
  await seedQueued("CORE", "First in the queue");
  const moves = [];
  for (let index = 1; index <= count; index += 1) {
    moves.push(await seedQueued("CORE", `Refused move ${index}`));
  }
  return moves;
}

export async function openWithRefusedMoves(
  page: Page,
  refusedKeys: readonly string[],
  path: string
): Promise<Locator> {
  for (const key of refusedKeys) await refuseChanges(page, key);
  await page.goto("/projects/CORE/issues");
  for (const key of refusedKeys) {
    await refuseStartNext(page, key);
    await page.getByRole("checkbox", { name: `Select ${key}`, exact: true }).uncheck();
  }
  const rows = pendingWrites(page).locator("[data-pending-write]");
  await expect(rows).toHaveCount(refusedKeys.length);
  await page.goto(path);
  await expect(rows).toHaveCount(refusedKeys.length);
  for (const key of refusedKeys) await expect(pendingWrites(page)).toContainText(key);
  return rows;
}

export async function seedFillers(): Promise<void> {
  await Promise.all(
    Array.from({ length: 40 }, (_, index) =>
      createIssue({ project: "CORE", title: `Filler issue number ${index}` })
    )
  );
}
