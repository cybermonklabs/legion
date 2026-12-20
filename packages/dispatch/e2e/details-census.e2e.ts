/** A one-off spec, on a scratch branch at 5fd36169 only: it seeds the rows' page, opens today's
 *  Details and writes its census (`e2e/tools/details-census.ts`) to DETAILS_CENSUS_OUT. */
import { mkdir, writeFile } from "node:fs/promises";
import { dirname } from "node:path";

import { seedHeaderSidebar } from "./header-sidebar-seed";
import { openIssueDetails } from "./issue-details";
import { resetDatabase } from "./reset";
import { expect, test } from "./test";
import { censusOfDetails } from "./tools/details-census";
import { asUser } from "./users";

test.beforeEach(async () => {
  await resetDatabase();
});

test("the census of today's Details on the rows' seeded page", async ({ browser }) => {
  const scene = await seedHeaderSidebar();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(`/issues/${scene.issue}`);
    await expect(page.getByTestId("issue-header").getByRole("heading", { level: 1 })).toHaveText(scene.title);
    await openIssueDetails(page);
    await expect(page.getByTestId("issue-details-repository")).toBeVisible();
    const census = await censusOfDetails(page, scene.issue);
    const out = process.env.DETAILS_CENSUS_OUT ?? "/work/out/header-details-census.json";
    await mkdir(dirname(out), { recursive: true });
    await writeFile(out, `${JSON.stringify(census, null, 2)}\n`);
    expect(census.length).toBeGreaterThan(5);
  } finally {
    await context.close();
  }
});
