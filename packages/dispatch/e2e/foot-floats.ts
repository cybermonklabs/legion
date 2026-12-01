/** How a row shows both floats of the foot of the screen (`web/src/hooks/useFootInset.ts`):
 *  Pending changes, which a refused change leaves open, and the update banner, which shows once
 *  every live process serves a build the page does not run. The rows of
 *  `e2e/issues-table.e2e.ts` and `e2e/foot-sweep.e2e.ts` that read the foot show them this way. */
import type { DashboardBuildV2 } from "../web/src/api/types";
import { createIssue, createProject, patchIssue } from "./api";
import { pendingWrites } from "./keyed-writes";
import { expect, type Locator, type Page } from "./test";

/** The update banner (`DeploymentResilience`), gone while no update shows. */
export function updateBanner(page: Page): Locator {
  return page.getByRole("status", { name: "A new version is available" });
}

/** Routes `page` so that every `PATCH` of the issue `refusedKey` is refused, which leaves the
 *  change pending. */
export async function refuseChanges(page: Page, refusedKey: string): Promise<void> {
  await page.route(`**/api/v2/issues/${refusedKey}`, async (route) => {
    if (route.request().method() === "PATCH")
      await route.fulfill({ status: 403, json: { error: "Move refused" } });
    else await route.continue();
  });
}

/** Routes `page` so that every live process serves one build the page does not run
 *  (`deploymentChanged`), which shows the update banner: `GET /api/v2/dashboard-builds` answers a
 *  page of that one build, whose entry chunk the page did not load. */
export async function routeNewBuild(page: Page): Promise<void> {
  const next: DashboardBuildV2 = { entry: "/assets/index-next.js", serving: true };
  await page.route("**/api/v2/dashboard-builds", (route) =>
    route.fulfill({ json: { items: [next], limit: 50, offset: 0, total: 1 } })
  );
}

/** Routes `page` so that both floats can show: every `PATCH` of the issue `refusedKey` is
 *  refused (`refuseChanges`), which leaves the change pending, and every live process serves one
 *  build the page does not run (`routeNewBuild`), which shows the update banner. */
export async function routeFloats(page: Page, refusedKey: string): Promise<void> {
  await refuseChanges(page, refusedKey);
  await routeNewBuild(page);
}

/** Opens `path` on `page`, routed by `routeFloats`, with both floats shown: a change to
 *  `refusedKey` refused on the issues table, which Pending changes keeps across the load, and
 *  the banner, which the page shows from the builds the route answers. */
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

/** Loads `path` on `page` again with the update banner shown, as a load of the page shows it
 *  from the builds `routeFloats` answers; Pending changes keeps the change to `refusedKey`
 *  across the load. */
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

/** Dismisses the update banner, which stays dismissed for the page's life. */
export async function dismissBanner(page: Page): Promise<void> {
  const banner = updateBanner(page);
  await banner.getByRole("button", { name: "Dismiss update notice" }).click({ timeout: 5_000 });
  await expect(banner).toHaveCount(0);
}

/** Discards the refused change, which closes Pending changes. */
export async function discardPending(page: Page): Promise<void> {
  const pending = pendingWrites(page);
  await pending.getByRole("button", { name: "Discard", exact: true }).click({ timeout: 5_000 });
  await expect(pending).toHaveCount(0);
}

/** The project CORE with an epic and an issue in it, whose move out of the epic `routeFloats`
 *  refuses. Answers that issue. */
export async function seedRefusedMove() {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Parser rollout" });
  await patchIssue(epic.key, { labels: ["epic"] });
  return createIssue({ project: "CORE", parent: epic.key, title: "Refused move" });
}

/** Issues enough to run the issues table's box, and the Board's Triage column, past the window
 *  at every size. Nothing reads their order among themselves, so they go out side by side. */
export async function seedFillers(): Promise<void> {
  await Promise.all(
    Array.from({ length: 40 }, (_, index) =>
      createIssue({ project: "CORE", title: `Filler issue number ${index}` })
    )
  );
}
