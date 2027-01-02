/** @stack real throwaway record of what a reader sees in Details after adding the eleventh label,
 *  the fourth on a phone. Never merged. */
import { mkdirSync } from "node:fs";

import { labelsControlName } from "../web/src/features/issue/IssueLabels";
import { ANSWER_LINES, CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { createIssue, createProject, getIssue, patchIssue } from "./api";
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { asUser } from "./users";

const ADDED = "added-label";
const PHONE = {
  deviceScaleFactor: 2,
  hasTouch: true,
  isMobile: true,
  viewport: { height: 844, width: 390 },
};
const CASES = [
  { before: 10, options: {}, tag: "1440", viewport: { height: 900, width: 1440 } },
  { before: 3, options: PHONE, tag: "390", viewport: PHONE.viewport },
];

test("sdb record of a label added in Details", async ({ browser }) => {
  test.setTimeout(300_000);
  const dir = `${process.env.SDB_PICS ?? test.info().outputDir}/added-label`;
  mkdirSync(dir, { recursive: true });
  await createProject({ key: "ADL", name: "Added labels" });
  for (const { before, options, tag, viewport } of CASES) {
    const labels = Array.from(
      { length: before },
      (_, i) => `lab-${String(i + 1).padStart(2, "0")}`
    );
    const { key } = await createIssue({
      force: true,
      project: "ADL",
      title: `Labels at ${tag} px`,
    });
    await patchIssue(key, { labels } as never);
    const context = await asUser(browser, "alice", options);
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await page.setViewportSize(viewport);
    await gotoIssue(page, `/issues/${key}/conversation`);
    await page.waitForTimeout(2_000);
    if (!(await marginShell(page).isVisible())) await openDetails(page);
    await page.waitForTimeout(1_000);
    const row = detailsRow(page, PROPERTY_LABELS.labels);
    const read = async (when: string) => {
      const drawn = await row.locator("[data-author-text]").allTextContents();
      const more = await row.getByRole("button", { name: /^Show more/u }).allTextContents();
      const seen = await row.getByText(ADDED, { exact: true }).isVisible();
      console.log(
        `SDB-ADDED ${tag} ${when}: drawn=${JSON.stringify(drawn)} more=${JSON.stringify(more)} added-visible=${seen}`
      );
    };
    await read("before");
    await row
      .getByRole("button", {
        name: labelsControlName(key, {
          labels,
          saving: false,
          words: { ANSWER_LINES, CONTROL_LABELS },
        }),
      })
      .click();
    const search = page.getByRole("combobox", { name: "Search or create label" });
    await search.fill(ADDED);
    await expect(page.getByRole("option", { name: `Create "${ADDED}"` })).toBeVisible();
    await search.press("Enter");
    await expect.poll(async () => (await getIssue(key)).labels ?? []).toContain(ADDED);
    await page.keyboard.press("Escape");
    await page.waitForTimeout(1_500);
    await read("after");
    await page.screenshot({
      animations: "disabled",
      caret: "hide",
      path: `${dir}/${tag}-page.png`,
    });
    await marginShell(page).screenshot({
      animations: "disabled",
      path: `${dir}/${tag}-details.png`,
    });
    console.log(`SDB-SHOT ${tag}`);
    await context.close();
  }
});
