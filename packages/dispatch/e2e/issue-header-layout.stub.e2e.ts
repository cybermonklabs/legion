/** @stack stub
 *  Every issue tab in the layout stress issue is whole and opens its panel. The row runs
 *  against its recording (packages/dispatch/e2e/stub/README.md, "The stubbed layer"); re-record
 *  after a change to the stress layer or to what the page reads:
 *  `bun run e2e:stub:record -- issue-header-layout.stub`. */
import { expect, type Page } from "@playwright/test";

import { expectTimeout } from "./expect-timeout";
import { expectPinnedFaces, pinFontFaces } from "./layout-check";
import type { LayoutSeed } from "./layout-routes";
import { seedLayoutStress } from "./layout-seed";
import { routeLayoutSockets } from "./layout-sockets";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    request: "GET //127.0.0.1/api/v1/asks/3f8a4ec3-208f-4bd0-9333-2c437087923c",
    row: "every issue tab lies inside the tab list and the viewport, and opens its panel, at 360 and 1280 px",
  },
  {
    project: "stub",
    request:
      "GET //127.0.0.1/api/v1/reference-reads?read=%2Fapi%2Fv1%2Fasks%2F3f8a4ec3-208f-4bd0-9333-2c437087923c",
    row: "every issue tab lies inside the tab list and the viewport, and opens its panel, at 360 and 1280 px",
  },
  {
    project: "stub",
    request:
      "PUT //127.0.0.1/api/v1/me/issues/CORE-1/state body:d754cbe1ba52cbc7130eeb98fcd0ac621fd1ae85c67ee4ee7937338d077f228b",
    row: "every issue tab lies inside the tab list and the viewport, and opens its panel, at 360 and 1280 px",
  },
  {
    project: "stub",
    request:
      "PUT //127.0.0.1/api/v1/me/issues/CORE-1/state body:f2122825ce102ce61460f4f00981d1bac71bf9225868a2a1bdb3f0c8451183db",
    row: "every issue tab lies inside the tab list and the viewport, and opens its panel, at 360 and 1280 px",
  }
);

const test = stubbed(() => seedLayoutStress({ boundMs: expectTimeout }));

test.use({ abortsUnanswered });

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
  await expect(page.getByRole("tablist", { name: "Issue detail" }).getByRole("tab")).toHaveCount(
    11
  );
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
      for (const tab of await tabs.all()) {
        await tab.click();
        await expect(tab).toHaveAttribute("aria-selected", "true");
        const panel = page.locator(`[id="${await tab.getAttribute("aria-controls")}"]`);
        await expect(panel, `${await tab.textContent()}'s panel at ${width} px`).toBeVisible();
      }
    }
  } finally {
    keep();
  }
});
