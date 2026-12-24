/** @stack real the backlink count's worker, which a test hook holds off the row's own two issues,
 *  and the stored count the new page's issue read answers */

import { createComment, createIssue, createProject, getIssueStoredCount } from "./api";
import {
  holdBacklinkIssues,
  releaseBacklinkHold,
  watchFirstShownCount,
} from "./backlink-count-pages-helpers";
import { queryQNull, readStoredCounts } from "./corpus-test";
import { gotoIssue, openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { type Browser, expect, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";
import { asUser } from "./users";

const MARGIN = '[data-referenced-by-control="margin"]';

type Choice = "setting" | "address";

async function expectFirstDrawing(
  browser: Browser,
  issue: string,
  choice: Choice,
  expected: string
): Promise<void> {
  const context = await asUser(browser, "alice");
  try {
    if (choice === "setting") await withIssuePage(context, "alice");
    const page = await context.newPage();
    const reads = await watchLoad(page);
    const firstShown = await watchFirstShownCount(page, MARGIN);
    await gotoIssue(
      page,
      choice === "setting" ? `/issues/${issue}` : `/issues/${issue}?issue_page=new`
    );
    await openDetails(page);
    const control = page.locator(MARGIN);
    await expect(control, `${issue} (${choice}): the new page drew no Referenced by`).toBeVisible();
    expect(await firstShown(), `${issue} (${choice}): the new page's first drawing`).toBe(expected);
    await expectNothingLater(page, reads, () => expect(control).toBeVisible());
    await expect(
      control,
      `${issue} (${choice}): the new page once its load settled`
    ).toHaveAccessibleName(expected);
  } finally {
    await context.close();
  }
}

test("the new page's first drawing never shows a live number", async ({ browser }) => {
  test.setTimeout(120_000);
  await createProject({ key: "DRAW", name: "First drawing" });
  const unfilled = "DRAW-1";
  const trailing = "DRAW-2";
  try {
    await holdBacklinkIssues([unfilled]);
    expect((await createIssue({ project: "DRAW", title: "Never counted" })).key).toBe(unfilled);

    expect((await createIssue({ project: "DRAW", title: "Counted once" })).key).toBe(trailing);
    await expect
      .poll(
        async () => {
          const stored = (await getIssueStoredCount(trailing)).referenced_by_count;
          return stored !== null && stored === (await queryQNull(trailing));
        },
        { message: `${trailing}'s stored read never answered its live count`, timeout: 30_000 }
      )
      .toBe(true);
    await holdBacklinkIssues([trailing]);
    const storedAtHold = (await readStoredCounts([trailing]))[trailing]?.count;
    expect(storedAtHold, `${trailing} holds no stored count under the hold`).toEqual(
      expect.any(Number)
    );
    await createComment(trailing, { body: `One more citation of dispatch://${trailing}.` });
    await expect
      .poll(() => queryQNull(trailing), {
        message: `${trailing}'s live count never took the comment's citation`,
        timeout: 30_000,
      })
      .toBeGreaterThan(storedAtHold as number);

    expect(
      (await readStoredCounts([unfilled]))[unfilled]?.stored,
      `the worker counted ${unfilled} through its hold`
    ).toBe(false);
    expect(
      await queryQNull(unfilled),
      `${unfilled} has no live count for a first drawing to show`
    ).toBeGreaterThan(0);
    const trailingStored = (await readStoredCounts([trailing]))[trailing]?.count;
    expect(trailingStored, `the worker counted ${trailing} again through its hold`).toBe(
      storedAtHold
    );
    expect(
      await queryQNull(trailing),
      `${trailing}'s live count does not lead its stored count`
    ).toBeGreaterThan(trailingStored as number);

    for (const choice of ["setting", "address"] as const) {
      await expectFirstDrawing(browser, unfilled, choice, "Referenced by");
      await expectFirstDrawing(browser, trailing, choice, `Referenced by (${trailingStored})`);
    }
  } finally {
    await releaseBacklinkHold([unfilled, trailing]);
  }
});
