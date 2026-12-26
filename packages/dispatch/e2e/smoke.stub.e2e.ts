/** @stack stub
 *  The signed-in reader's empty Inbox. It reads only what the page draws, and its answers come
 *  from the world this row states, not from a committed recording
 *  (packages/dispatch/e2e/stub/fixtures). The anonymous reader's row stayed in `smoke.e2e.ts`:
 *  this fixture's page is signed in, because the shell endpoints answer `/auth/whoami`. */
import { expect } from "@playwright/test";

import { shellEndpoints } from "./stub/fixtures/endpoints/shell";
import { fixtured } from "./stub/fixtures/fixtured";
import { person } from "./stub/fixtures/world";

const test = fixtured(shellEndpoints, { signedInAs: person("alice") });

test("an authenticated user sees their empty inbox", async ({ page, world }, testInfo) => {
  await page.goto("/");

  await expect(page.getByText(`Signed in as ${world.signedInAs.login}`)).toBeVisible();
  await expect(page.getByText("Nothing needs you")).toBeVisible();
  await page.screenshot({ path: testInfo.outputPath("empty-inbox.png"), fullPage: true });
});
