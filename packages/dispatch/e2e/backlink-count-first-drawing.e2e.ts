/** @stack real the backlink count's worker, which a test hook holds off the rows' own issues, the
 *  stored count the new page's issue read answers, and the live notice that brings each open page
 *  its new count */

import type { BrowserContext, Page } from "@playwright/test";

import {
  createComment,
  createIssue,
  createProject,
  deleteComment,
  getIssueStoredCount,
} from "./api";
import type { IssuePageKind } from "./awaited-saves";
import {
  COUNT_CONTROL,
  type CountRects,
  countRects,
  expectRectsHeld,
  holdBacklinkIssues,
  openIssueOnPage,
  releaseBacklinkHold,
  reserveDocumentForAuthor,
  watchFirstShownCount,
} from "./backlink-count-pages-helpers";
import { queryQNull, readStoredCounts } from "./corpus-test";
import { openIssueDetails } from "./issue-details";
import { gotoIssue, openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { type Browser, expect, test } from "./test";
import {
  type ApiRequests,
  expectNothingLater,
  expectQueriesSettled,
  watchApiRequests,
  watchLoad,
} from "./traffic";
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

interface OpenPage {
  readonly drawn: { readonly rects: CountRects; readonly words: string }[];
  readonly kind: IssuePageKind;
  readonly page: Page;
  readonly traffic: ApiRequests;
  readonly width: number;
}

async function expectControlHeld(browser: Browser, uncited: string, citing: string): Promise<void> {
  await holdBacklinkIssues([uncited]);
  const issue = await createIssue({ project: "DRAW", title: "Cited later" }, { login: "bob" });
  expect(issue.key).toBe(uncited);
  await reserveDocumentForAuthor(issue.primary_artifact_id);
  expect(await queryQNull(uncited), `${uncited} must have no reference alice may see`).toBe(0);
  expect(
    (await readStoredCounts([uncited]))[uncited]?.stored,
    `the worker counted ${uncited} through its hold`
  ).toBe(false);

  const contexts: BrowserContext[] = [];
  const open: OpenPage[] = [];
  const expectDrawn = async (words: Readonly<Record<IssuePageKind, string>>) => {
    for (const { drawn, kind, page, traffic, width } of open) {
      const box = page.locator(
        `[data-referenced-by-control="${COUNT_CONTROL[kind]}"] [data-referenced-by-count-box]`
      );
      await expectQueriesSettled(page, traffic, () =>
        expect(box, `the ${kind} page's number at ${width} px`).toHaveText(words[kind], {
          timeout: 30_000,
        })
      );
      const rects = await countRects(page, COUNT_CONTROL[kind]);
      for (const before of drawn) {
        const change = `"${before.words}" to "${words[kind]}"`;
        expectRectsHeld(before.rects, rects, `${kind} page at ${width} px, ${change}`);
      }
      drawn.push({ rects, words: words[kind] });
    }
  };
  try {
    for (const [width, height] of [
      [1440, 900],
      [390, 844],
    ] as const) {
      for (const kind of ["today", "new"] as const) {
        const context = await asUser(browser, "alice", { viewport: { height, width } });
        contexts.push(context);
        const page = await context.newPage();
        const traffic = watchApiRequests(page);
        await openIssueOnPage(page, uncited, kind);
        await (kind === "new" ? openDetails(page) : openIssueDetails(page));
        open.push({ drawn: [], kind, page, traffic, width });
      }
    }
    await expectDrawn({ new: "", today: "0" });
    await releaseBacklinkHold([uncited]);
    await expectDrawn({ new: "(0)", today: "0" });
    await createComment(citing, { body: `Cites dispatch://${uncited}.` });
    await expectDrawn({ new: "(1)", today: "1" });
    await createComment(citing, {
      body: Array.from(
        { length: 98 },
        (_, index) => `Citation ${index + 1} of dispatch://${uncited}.`
      ).join("\n\n"),
    });
    await expect
      .poll(() => queryQNull(uncited), {
        message: `${uncited}'s citations must reach the digit boundary`,
        timeout: 30_000,
      })
      .toBe(99);
    await expectDrawn({ new: "(99)", today: "99" });
    const boundary = await createComment(citing, { body: `Cites dispatch://${uncited} again.` });
    await expectDrawn({ new: "(100)", today: "100" });
    await deleteComment(boundary.id);
    await expectDrawn({ new: "(99)", today: "99" });
  } finally {
    for (const context of contexts) await context.close();
  }
}

// SLOW(>=2s): three issues, digit-boundary citations, stored counts, and eight cold loads.
test("the new page's first drawing never shows a live number", async ({ browser }) => {
  test.setTimeout(120_000);
  await createProject({ key: "DRAW", name: "First drawing" });
  const unfilled = "DRAW-1";
  const trailing = "DRAW-2";
  const uncited = "DRAW-3";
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

    await expectControlHeld(browser, uncited, trailing);
  } finally {
    await releaseBacklinkHold([unfilled, trailing, uncited]);
  }
});
