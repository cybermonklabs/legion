/** @stack real throwaway pictures of the Approval row in Details at 1440 px. Never merged. */
import { mkdirSync, writeFileSync } from "node:fs";

import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { gotoIssue, marginShell, openDetails, phase, viewportAt } from "./issue-page";
import { detailsRow, seedDetailsIssue } from "./issue-page-h";
import { expect, test } from "./test";

test("sdb approval row pictures", async ({ browser }) => {
  test.setTimeout(180_000);
  const dir = process.env.SDB_PICS ?? "/work/pics";
  const side = process.env.SDB_SIDE ?? "side";
  mkdirSync(dir, { recursive: true });
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one } = seeded.keys;
    await page.setViewportSize(viewportAt(1440));
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    const row = detailsRow(page, PROPERTY_LABELS.approval);
    await expect(row).toBeVisible();
    await page.waitForTimeout(4_000);
    await row.scrollIntoViewIfNeeded();
    await row.screenshot({ path: `${dir}/${side}-approval-row.png` });
    await marginShell(page).screenshot({ path: `${dir}/${side}-details.png` });
    const words = await row.innerText();
    const html = await row.innerHTML();
    writeFileSync(`${dir}/${side}-approval-row.txt`, `${words}\n----\n${html}\n`);
  });
});
