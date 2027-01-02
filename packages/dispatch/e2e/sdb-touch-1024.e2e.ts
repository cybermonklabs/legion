/** @stack real throwaway measure of touch presses on Details' Pin, Approve and Request changes at
 *  1024 px. Never merged. */
import { createComment } from "./api";
import { designFindings, pressFaults } from "./design-audits";
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { seedDetailsIssue } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { asUser } from "./users";

test("sdb touch presses in Details at 1024 px", async ({ browser }) => {
  test.setTimeout(300_000);
  const seeded = await seedDetailsIssue();
  const { one } = seeded.keys;
  for (const body of ["A first note in the history.", "A second note in the history."]) {
    await createComment(one, { body });
  }
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1024 },
  });
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await gotoIssue(page, `/issues/${one}/conversation`);
    await page.waitForTimeout(2_000);
    if (!(await marginShell(page).isVisible())) await openDetails(page);
    await page.waitForTimeout(1_500);
    const coarse = await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches);
    console.log(`SDB-PRESS coarse=${coarse}`);
    const details = marginShell(page);
    await expect(details).toBeVisible();
    const measure = async (name: string, exact: boolean) => {
      const controls = details.getByRole("button", { exact, name });
      const count = await controls.count();
      console.log(`SDB-PRESS ${name}: ${count} controls`);
      for (let index = 0; index < count; index += 1) {
        const control = controls.nth(index);
        if (!(await control.isVisible())) {
          console.log(`SDB-PRESS ${name}#${index}: not visible`);
          continue;
        }
        const faults = await pressFaults(control, ":is(a, button)");
        const missed = faults.filter((fault) => fault.startsWith("a press at")).length;
        console.log(
          `SDB-PRESS ${name}#${index}: missed ${missed} of 9 points; faults=${JSON.stringify(faults)}`
        );
      }
    };
    for (const root of ['[data-testid="desktop-margin-shell"]', "aside[data-details]"]) {
      const found = await designFindings(page, root, "presses");
      console.log(`SDB-AUDIT ${root}: ${found.length} findings`);
      for (const line of found) console.log(`SDB-AUDIT ${root}: ${line}`);
    }
    await measure("Pin", true);
    await measure("Approve", true);
    await measure("Request changes", true);
    await page.screenshot({ path: `${test.info().outputDir}/details-1024.png` });
  } finally {
    await context.close();
  }
});
