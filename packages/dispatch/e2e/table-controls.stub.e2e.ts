/** @stack stub Opening a row keeps the Inbox reading pane alongside the list, and using
 *  the controls on each surface does not move the first row. */
import { expect } from "@playwright/test";
import { expectOpeningWidths, inboxPane } from "./inbox-pane";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";
import {
  expectNoGrowth,
  isPhoneProject,
  openSurface,
  STUBBABLE_SURFACES,
  seedSurfaces,
  widthsOf,
} from "./table-controls";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    request: "GET //stub/api/v1/artifacts/ed5e7a28-ea30-4b5a-8ac4-a4dc73b6b73b/text",
    row: "k-no-growth: no narrowing, panel, display menu or selection moves the first row of a page on the bar's slots, in the layout its bar's width gives @phone",
  },
  {
    project: "stub",
    request: "GET //stub/api/v1/search?q=rollout",
    row: "k-no-growth: no narrowing, panel, display menu or selection moves the first row of a page on the bar's slots, in the layout its bar's width gives @phone",
  },
  {
    project: "stub",
    request: "GET //stub/api/v1/asks/f08be8f4-5cc5-4b23-bc8d-945471757f74",
    row: "k-no-growth: no narrowing, panel, display menu or selection moves the first row of a page on the bar's slots, in the layout its bar's width gives @phone",
  },
  {
    project: "stub-phone",
    request: "GET //stub/api/v1/artifacts/1b2260d8-4fb9-4c86-8673-a609c7c990c8/text",
    row: "k-no-growth: no narrowing, panel, display menu or selection moves the first row of a page on the bar's slots, in the layout its bar's width gives @phone",
  },
  {
    project: "stub-phone",
    request: "GET //stub/api/v1/search?q=rollout",
    row: "k-no-growth: no narrowing, panel, display menu or selection moves the first row of a page on the bar's slots, in the layout its bar's width gives @phone",
  }
);

const test = stubbed(seedSurfaces);

test.use({ abortsUnanswered });

// If this test fails because it is brittle, delete it.
test("the Inbox is rows with their marks and no table, and opening one opens the reading pane at its own width", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const surface = await openSurface(page, "Inbox", scene);
  const rows = page.locator("[data-inbox-row]");
  await expect(rows, "the Inbox lists no rows").not.toHaveCount(0);
  expect(
    await page.locator("table").count(),
    "the Inbox draws a table, so its items are a grid of columns rather than rows"
  ).toBe(0);
  const marked = await rows.evaluateAll((nodes) =>
    nodes.map((node) => node.querySelectorAll("td").length)
  );
  expect(marked, "an Inbox row holds table cells").toEqual(marked.map(() => 0));

  await rows.first().locator("time").first().click();
  await expect(inboxPane(page), "opening an item opened no reading pane").toBeVisible();
  await expectOpeningWidths(page);
  await expect(surface.row, "the control row went with the reading pane").toHaveCount(1);
});

// SLOW(>=2s): eight pages at each of this project's widths, each driven through four acts.
// If this test fails because it is brittle, delete it.
test("k-no-growth: no narrowing, panel, display menu or selection moves the first row of a page on the bar's slots, in the layout its bar's width gives @phone", async ({
  page,
  scene,
}, testInfo) => {
  test.setTimeout(420_000);
  const phone = isPhoneProject(testInfo);
  for (const size of widthsOf(page, testInfo)) {
    if (!phone) await page.setViewportSize(size);
    for (const name of STUBBABLE_SURFACES) {
      await expectNoGrowth(page, name, scene, size, phone, { unmoved: true });
    }
  }
});
