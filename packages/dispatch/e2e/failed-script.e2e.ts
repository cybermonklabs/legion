/** @stack real a page's script is a file of the served build */
import type { Page } from "@playwright/test";

import { createProject } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

const PRIORITIES = /\/assets\/PrioritiesPage-[\w-]+\.js$/;

const heading = (page: Page) =>
  page.getByTestId("main-content").getByRole("heading", { level: 1, name: "Priorities" });

test.beforeEach(async () => {
  await createProject({ key: "CORE", name: "Core" });
});

// SLOW(>=2s): the page is refused its script, and loads itself again for it.
test("a page whose script is refused once is drawn after the reload @webkit @firefox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/projects/CORE/issues");
    await expect(page.getByRole("link", { name: /^Priorities/u })).toBeVisible();
    let refused = 0;
    await page.route(PRIORITIES, async (route) => {
      refused += 1;
      if (refused === 1) await route.fulfill({ status: 404 });
      else await route.continue();
    });
    await page.getByRole("link", { name: /^Priorities/u }).click();
    await expect.poll(() => refused).toBeGreaterThan(0);
    await expect(heading(page)).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the page's script is asked for with no network, then the network is back.
test("a page asked for with no network is drawn once the network is back and the reader presses again @webkit @firefox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/projects/CORE/issues");
    const link = page.getByRole("link", { name: /^Priorities/u });
    await expect(link).toBeVisible();
    await page.waitForLoadState("networkidle");
    await context.setOffline(true);
    await link.click();
    await expect(page.getByRole("alert").first()).toBeVisible();
    await context.setOffline(false);
    await page.getByRole("button", { name: "Reload Dispatch" }).first().click();
    await expect(heading(page)).toBeVisible();
  } finally {
    await context.close();
  }
});
