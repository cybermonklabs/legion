import { writeFile } from "node:fs/promises";
import { expect, test } from "./test";
import { readInboxPanels } from "./tools/inbox-panels-census";
import { seedEveryField } from "./inbox-view";

// SLOW(>=2s): seeds and reads the live Inbox before writing the fixture.
test("record Inbox Filter and View from the merge base", async ({ page }, testInfo) => {
  await seedEveryField();
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/");
  await expect(page.locator("[data-inbox-row]").first()).toBeVisible();
  const census = await readInboxPanels(page);
  const body = JSON.stringify(census, null, 2);
  await writeFile(testInfo.outputPath("inbox-panels.json"), `${body}\n`);
  console.log(`INBOX_PANELS_CENSUS=${JSON.stringify(census)}`);
});
