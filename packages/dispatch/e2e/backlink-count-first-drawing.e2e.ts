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

/** How the reader reaches the new page: the setting stored for their login, or `issue_page=new`
 *  in the address with nothing stored. */
type Choice = "setting" | "address";

/** A cold load of the new page of `issue`, in a context of its own so that no read of an earlier
 *  load is in its cache, which fails unless the count control's name is `expected` in the first
 *  frame that shows the control and again once the load has settled. */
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

// The new page reads its own issue in the stored form, so its first drawing shows the count the
// worker stored, or Referenced by with no number before the worker has counted the issue: a live
// number there comes from a read in another form. The row holds the worker off its own two issues
// alone, so the counts of the other rows on the same stack go on.
// SLOW(>=2s): a project, two issues and a comment written, a wait for the worker's first count, and
// four cold loads of the new page.
test("the new page's first drawing never shows a live number", async ({ browser }) => {
  // Four cold loads that each wait for their reads to settle, after two waits on the worker.
  test.setTimeout(120_000);
  await createProject({ key: "DRAW", name: "First drawing" });
  const unfilled = "DRAW-1";
  const trailing = "DRAW-2";
  try {
    // Held before it exists, so neither the fill nor the mark loop ever counts it.
    await holdBacklinkIssues([unfilled]);
    expect((await createIssue({ project: "DRAW", title: "Never counted" })).key).toBe(unfilled);

    expect((await createIssue({ project: "DRAW", title: "Counted once" })).key).toBe(trailing);
    // Held once its stored read answers its live count, so that no count pass already under way
    // stores another number after the hold.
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
