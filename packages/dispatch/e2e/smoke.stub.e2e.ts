/** @stack stub
 *  The signed-in reader's empty Inbox. It reads only what the page draws, so it runs against typed
 *  API builders rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed
 *  layer"). The anonymous reader's row stayed in `smoke.e2e.ts`: this fixture's page is signed
 *  in, because the fixture answers `/auth/whoami`. */
import { expect } from "@playwright/test";

import type { SmokeScene } from "./stub/answers/states/smoke";
import { stubbed } from "./stub/stub-test";

const test = stubbed<SmokeScene>();

test("an authenticated user sees their empty inbox @pr", async ({ page, scene }, testInfo) => {
  await page.goto("/");

  await expect(page.getByText(`Signed in as ${scene.person}`)).toBeVisible();
  await expect(page.getByText("Nothing needs you")).toBeVisible();
  await page.screenshot({ path: testInfo.outputPath("empty-inbox.png"), fullPage: true });
});
