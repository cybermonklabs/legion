/** @stack stub
 *  Every issue tab and every view of Conversation in the layout stress issue is whole and opens
 *  its panel. The row runs against its recording (packages/dispatch/e2e/stub/README.md, "The
 *  stubbed layer"); re-record after a change to the stress layer or to what the page reads:
 *  `bun run e2e:stub:record -- issue-header-layout.stub`. */
import { expect, type Page } from "@playwright/test";

import { expectTimeout } from "./expect-timeout";
import { expectView, type IssueView, openView, viewButton, viewPanel } from "./issue-views";
import { expectPinnedFaces, pinFontFaces } from "./layout-check";
import type { LayoutSeed } from "./layout-routes";
import { seedLayoutStress } from "./layout-seed";
import { routeLayoutSockets } from "./layout-sockets";
import { markIssuesRead } from "./stub/read-issues";
import { stubbed } from "./stub/stub-test";

const test = stubbed(async () => {
  const seeded = await seedLayoutStress({ boundMs: expectTimeout });
  await markIssuesRead([seeded.issue]);
  return seeded;
});

const VIEWS: readonly IssueView[] = ["All", "Spec", "Verification", "Plan", "Decisions"];

test.use({ locale: "en-US", timezoneId: "UTC" });

async function openIssue(page: Page, scene: LayoutSeed, width: number): Promise<void> {
  await page.clock.setFixedTime(new Date(Date.parse(scene.seededAt) + 60_000));
  await page.setViewportSize({ height: 900, width });
  await pinFontFaces(page);
  await page.goto(`/issues/${scene.issue}/conversation`);
  await expectPinnedFaces(page);
  const header = page.getByTestId("issue-header");
  await expect(header.getByRole("heading", { level: 1 })).toBeVisible();
  await expect(header.getByTestId("issue-claim")).toBeVisible();
  await expect(header.locator('[data-layout-group="labels"] > *').first()).toBeVisible();
  const tabs = page.getByRole("tablist", { name: "Issue detail" });
  await expect(tabs.getByRole("tab", { exact: true, name: "Artifacts 5" })).toBeVisible();
  await expect(viewButton(page, "Plan")).toBeVisible();
  await expect(
    page
      .getByRole("group", { exact: true, name: "View" })
      .getByRole("button", { exact: true, name: "Steps" })
  ).toHaveCount(0);
  await expect(tabs.getByRole("tab", { selected: true })).toBeVisible();
}

// If this test fails because it is brittle, delete it.
test("every issue tab lies inside the tab list and the viewport, and opens its panel, at 360 and 1280 px", async ({
  page,
  scene,
}, testInfo) => {
  const keep = await routeLayoutSockets(page, testInfo);
  try {
    for (const width of [360, 1280]) {
      await openIssue(page, scene, width);
      const tablist = page.getByRole("tablist", { name: "Issue detail" });
      const tabs = tablist.getByRole("tab");
      const list = await tablist.boundingBox();
      expect(list, `the tab list's box at ${width} px`).not.toBeNull();
      const listLeft = list?.x ?? 0;
      const listRight = listLeft + (list?.width ?? 0);
      for (const tab of await tabs.all()) {
        const box = await tab.boundingBox();
        const name = await tab.textContent();
        const left = box?.x ?? Number.NEGATIVE_INFINITY;
        const right = left + (box?.width ?? Number.POSITIVE_INFINITY);
        expect(left, `${name} at ${width} px starts inside the tab list`).toBeGreaterThanOrEqual(
          listLeft - 0.5
        );
        expect(right, `${name} at ${width} px ends inside the tab list`).toBeLessThanOrEqual(
          listRight + 0.5
        );
        expect(left, `${name} at ${width} px starts inside the viewport`).toBeGreaterThanOrEqual(0);
        expect(right, `${name} at ${width} px ends inside the viewport`).toBeLessThanOrEqual(width);
      }
      for (const view of VIEWS) {
        const box = await viewButton(page, view).boundingBox();
        const left = box?.x ?? Number.NEGATIVE_INFINITY;
        const right = left + (box?.width ?? Number.POSITIVE_INFINITY);
        expect(left, `${view} at ${width} px starts inside the viewport`).toBeGreaterThanOrEqual(0);
        expect(right, `${view} at ${width} px ends inside the viewport`).toBeLessThanOrEqual(width);
      }
      for (const tab of await tabs.all()) {
        await tab.click();
        await expect(tab).toHaveAttribute("aria-selected", "true");
        const panel = page.locator(`[id="${await tab.getAttribute("aria-controls")}"]`);
        await expect(panel, `${await tab.textContent()}'s panel at ${width} px`).toBeVisible();
      }
      for (const view of VIEWS) {
        await openView(page, view);
        await expectView(page, view);
        await expect(viewPanel(page, view), `${view}'s panel at ${width} px`).toBeVisible();
      }
    }
  } finally {
    keep();
  }
});
