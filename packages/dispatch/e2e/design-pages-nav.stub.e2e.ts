/** @stack stub */
import { expect } from "@playwright/test";
import { designPageRows } from "./design-pages";
import { navRoot } from "./nav-column";
import { seedNavColumn } from "./nav-seed";

designPageRows([{
  name: "Navigation column",
  path: "/",
  focusRoots: [navRoot],
  audits: { nothingToRead: ["dots"] },
  seed: async () => {
    await seedNavColumn();
    return { path: "/" };
  },
  prepare: async (page, width) => {
    if (width < 1280) await page.getByRole("button", { name: "Open navigation" }).click();
    await expect(page.locator(`${navRoot} a[href="/projects/NAV"]`)).toBeVisible();
  },
}]);
