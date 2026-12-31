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

export async function openWithFloats(page: Page, refusedKey: string, path: string): Promise<void> {
  await page.goto("/projects/CORE/issues");
  await page.getByRole("checkbox", { name: `Select ${refusedKey}`, exact: true }).check();
  await page
    .getByRole("toolbar")
    .getByRole("button", { name: "Take out of epic" })
    .click({ timeout: 5_000 });
  await expect(pendingWrites(page)).toContainText(refusedKey);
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

export async function seedRefusedMove() {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Parser rollout" });
  await patchIssue(epic.key, { labels: ["epic"] });
  return createIssue({ project: "CORE", parent: epic.key, title: "Refused move" });
}

export async function seedRefusedMoves(count: number) {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Parser rollout" });
  await patchIssue(epic.key, { labels: ["epic"] });
  const moves = [];
  for (let index = 1; index <= count; index += 1) {
    moves.push(
      await createIssue({ project: "CORE", parent: epic.key, title: `Refused move ${index}` })
    );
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
    await page.getByRole("checkbox", { name: `Select ${key}`, exact: true }).check();
  }
  await page
    .getByRole("toolbar")
    .getByRole("button", { name: "Take out of epic" })
    .click({ timeout: 5_000 });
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
