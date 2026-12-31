/** @stack stub the signed-in reader's empty Inbox draws from the account and empty Inbox
 *  returned by the fixture. The anonymous reader's row runs on the real stack in `smoke.e2e.ts`. */
import { expect } from "@playwright/test";

import { shellEndpoints } from "./stub/fixtures/endpoints/shell";
import { fixtured } from "./stub/fixtures/fixtured";
import { person } from "./stub/fixtures/world";

const test = fixtured(shellEndpoints, { signedInAs: person("alice") });

test("an authenticated user sees their empty inbox", async ({ page, world }, testInfo) => {
  const inbox = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return (
      response.request().method() === "GET" &&
      url.pathname === "/api/v2/me/inbox" &&
      (url.searchParams.get("shape") ?? "list") === "list"
    );
  });
  await page.goto("/");

  await expect(page.getByText(`Signed in as ${world.signedInAs.login}`)).toBeVisible();
  const response = await inbox;
  expect(response.ok()).toBe(true);
  expect(await response.json()).toMatchObject({ items: [], total: 0 });
  await expect(page.locator("section[data-inbox-empty]")).toBeVisible();
  await expect(page.locator("[data-inbox-row]")).toHaveCount(0);
  await page.screenshot({ path: testInfo.outputPath("empty-inbox.png"), fullPage: true });
});
