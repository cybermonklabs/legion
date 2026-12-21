import { expect, type Locator, type Page } from "@playwright/test";

import { hasReadingPane, isPhone } from "./reading-pane";
import { clickExpandedControl, expandedState, settledState } from "./settled";

/**
 * The Inbox's reading column and, below the split width, its phone layout's reading view, for
 * the specs that drive the Inbox at whatever width their project gives them.
 *
 * The Inbox page draws short rows in `inbox-list` at every width. A short row keeps every
 * `data-inbox-*` attribute it had, its checkbox, its owner link, a kind badge, the question's
 * first line and its age. The row the reader picks shows its own surface - its document, or its
 * card - in `inbox-pane`, whose head carries that question's Snooze, its priority and its
 * "Assign to me". From `SPLIT_WIDTH` (`e2e/reading-pane.ts`) that pane is a column beside the
 * list, a row is always selected, and the selected row carries `data-inbox-selected="true"`.
 * Below it a row the reader opens is read in `inbox-reading-view` in place of the list and its
 * bar, which stay hidden until the view's own Back (or the browser's Back) brings them back at
 * that row. The drawer, at any width, is the list of cards it has always been: each row holds its
 * own card and its own controls.
 *
 * Each helper chooses its layout branch from the viewport's width, so one spec row runs
 * under `chromium` (1280 px, the column on) and `iphone` (390 px, the reading view).
 * Below the column's width, `selectRow` first waits for the drawn column to go, because the page
 * redraws after a resize rather than with it.
 */

/** The list column, which is the whole Inbox where no row is open below the column's width,
 *  inside `within`: the page, or a drawer. */
export function inboxList(within: Page | Locator): Locator {
  return within.getByTestId("inbox-list");
}

/** The open row's surface: the reading column, or below its width the reading view's body.
 *  Absent while no row is open, and in the drawer. */
export function inboxPane(page: Page): Locator {
  return page.getByTestId("inbox-pane");
}

/** Below the split width, the open row's reading view: its strip, with Back, over `inboxPane`. */
export function readingView(page: Page): Locator {
  return page.getByTestId("inbox-reading-view");
}

/** The reading view while it reads the row `id`. */
export function readingViewOf(page: Page, id: string): Locator {
  return readingView(page).and(page.locator(`[data-inbox-reading-row="${id}"]`));
}

/** The pane's one scroller, inside it: every flow draws what it shows in this box, and it is the
 *  focus stop the keyboard reaches - `l` hands it the focus, and Escape gives it back to the
 *  row. It is there wherever the pane is, and nowhere else. */
export function paneScroller(page: Page): Locator {
  return inboxPane(page).getByTestId("inbox-pane-scroller");
}

/** One question's row, at either width. */
export function inboxRow(page: Page, askId: string): Locator {
  return page.locator(`[data-inbox-row="${askId}"]`);
}

/** Reveals the exact checkbox a reader is about to press, without moving keyboard focus.
 * Compact wide rows hide it from the pointer until hover, focus or an existing selection. */
export async function revealInboxCheckbox(checkbox: Locator): Promise<Locator> {
  // Read whether the mounted checkbox can receive the next pointer action without hover.
  const hidden = await checkbox.evaluate(
    (input) => getComputedStyle(input).pointerEvents === "none"
  );
  if (hidden) await checkbox.locator("xpath=ancestor::*[@data-inbox-row][1]").hover();
  return checkbox;
}

/** The row the reading column is showing. */
export function selectedRow(page: Page): Locator {
  return inboxList(page).locator('[data-inbox-selected="true"]');
}

/**
 * Picks a row the way the pointer does. The click lands on the row's age, the one part of a
 * short row that is neither the owner link nor a control, so it reaches the row itself whatever
 * the question's length leaves on the line. From the column's width it selects the row and
 * leaves the focus on it; below it, it opens the row's reading view in place of the list, back
 * to the list first if another row's view is open.
 *
 * From the column's width the click waits for the column's own pick and its pane first. Once
 * every row the list will draw has arrived, the column selects one by itself
 * (`pane-selection.ts`), opens its pane and narrows the list. A click pressed before that pick
 * can be released over the pane the pick opened, and then it selects nothing.
 *
 * Below the column's width, `selectRow` waits for `inbox-pane-divider` to leave the page with
 * Playwright's retrying `toHaveCount(0)` assertion before its single `settledState` read of `open`,
 * `another open` and `list`. The Inbox switches layout in React after `useMediaQuery` gets the
 * media query's change event, not with the viewport resize. Until React commits, a read just
 * after narrowing from the column's width finds the old two-column layout's list and row
 * visible and takes the state for `list`. React then opens the selected row's reading view and
 * hides the list, so the click waits for a hidden row. The divider is drawn exactly while the
 * column stands beside the list with a row selected, the one layout from which narrowing opens
 * a reading view. Its absence checks the drawn layout. A hidden selected row is not the
 * condition: the Dismissed view's virtualizer can leave that row undrawn while the column is
 * still drawn.
 */
export async function selectRow(page: Page, askId: string): Promise<void> {
  const row = inboxRow(page, askId);
  if (hasReadingPane(page)) {
    await expect(inboxPane(page)).toBeVisible();
    await expect(selectedRow(page)).toHaveCount(1);
    await row.locator("time").first().click();
    await expect(row).toHaveAttribute("data-inbox-selected", "true");
    return;
  }
  // Below the split width React switches to the phone layout a frame or two after the window
  // shrinks: until it has, the list still stands beside the reading column and the row is still
  // visible in it, so the state read here would be the old layout's, and a click aimed at the row
  // lands on a row the switch hides a moment later. The page is in its phone layout once a
  // reading view stands over the list, or once the column has gone from beside it.
  await expect
    .poll(
      async () => (await readingView(page).isVisible()) || !(await inboxPane(page).isVisible()),
      {
        intervals: [20, 50, 100, 100, 500],
        message: `the Inbox still draws its reading column beside the list below the split width, before ${askId} is opened`,
      }
    )
    .toBe(true);
  const open = readingViewOf(page, askId);
  await expect(page.getByTestId("inbox-pane-divider")).toHaveCount(0);
  const state = await settledState(`the Inbox before ${askId} is opened`, [
    ["open", open],
    ["another open", readingView(page)],
    ["list", row],
  ]);
  if (state === "open") return;
  if (state === "another open") await backToList(page);
  await row.locator("time").first().click();
  await expect(open).toBeVisible();
}

/** Below the split width, presses the Back of the open reading view's strip, which brings the
 *  list back at the row it showed; nothing to do where the column stands beside the list. The
 *  view must be open: a row that finds the list instead has not reached the state it claims. */
export async function backToList(page: Page): Promise<void> {
  if (hasReadingPane(page)) return;
  await expect(readingView(page)).toBeVisible();
  await readingView(page)
    .getByRole("button", { exact: true, name: "Back to the Inbox list" })
    .click();
  await expect(readingView(page)).toHaveCount(0);
  await expect(inboxList(page)).toBeVisible();
}

/** The question's own card, in the pane of the row picked for it. */
export async function askCard(page: Page, askId: string): Promise<Locator> {
  await selectRow(page, askId);
  return inboxPane(page).getByTestId(`ask-${askId}`);
}

/** The open row's head: the box holding its controls - a question's priority, "Assign to me",
 *  its Snooze and the owner link beside them, a thread's Open page, copy button and Dismiss. In
 *  the pane at either width; on a phone under the reading view's More, which this presses open
 *  when it is closed. The strip that holds More slides away while the item is scrolled down, so
 *  this scrolls the item up a little first, as a reader does to bring it back. */
export async function headControls(page: Page): Promise<Locator> {
  if (!isPhone(page)) return inboxPane(page).locator("header").first();
  const more = readingView(page).getByRole("button", { exact: true, name: "More" });
  if ((await expandedState("the reading view's More", more)) === "shut") {
    const strip = readingView(page).locator("[data-inbox-reading-bar]");
    const place = await settledState("the reading view's strip", [
      ["away", readingView(page).locator("[data-inbox-reading-bar][data-inbox-strip-hidden]")],
      [
        "shown",
        readingView(page).locator("[data-inbox-reading-bar]:not([data-inbox-strip-hidden])"),
      ],
    ]);
    if (place === "away") {
      await paneScroller(page).evaluate((scroller) => scroller.scrollBy(0, -8));
      await expect(strip).not.toHaveAttribute("data-inbox-strip-hidden", "");
    }
    await clickExpandedControl("the reading view's More", more, "open");
  }
  return readingView(page).locator("[data-inbox-more-menu] header");
}

/** A question's own head (`headControls`), once its row is picked. */
export async function askControls(page: Page, askId: string): Promise<Locator> {
  await selectRow(page, askId);
  return headControls(page);
}

/** The box the Inbox's rows scroll in: the list column, which scrolls in itself beside the
 *  reading column, and the window where the list is the whole page. */
export function listScrollTop(page: Page): Promise<number> {
  if (hasReadingPane(page)) return inboxList(page).evaluate((list) => list.scrollTop);
  // Compact children can overflow a page-owned list without making it the scroller.
  return page.evaluate(() => window.scrollY);
}

/** Scrolls whichever box that is so the row's centre sits at the centre of what is visible. */
export async function centreRow(row: Locator): Promise<void> {
  await row.evaluate((node) => {
    const list = node.closest<HTMLElement>('[data-testid="inbox-list"]');
    const rect = node.getBoundingClientRect();
    if (list !== null && list.scrollHeight > list.clientHeight) {
      const box = list.getBoundingClientRect();
      list.scrollTop += rect.top + rect.height / 2 - (box.top + box.height / 2);
      return;
    }
    window.scrollBy(0, rect.top + rect.height / 2 - window.innerHeight / 2);
  });
}

/** Done, the Inbox's one view of the asks the reader answered and the threads they dismissed
 *  (dispatch://INFRA-8121/spec): `?show=done` (`features/inbox/inbox-route.ts`). */
export const DONE = "/?show=done";

/** Opens Done and the answered ask `askId`'s row in it, the way the pointer opens a row
 *  (`selectRow`): its reading column from `SPLIT_WIDTH`, else its reading view. The row's
 *  id is the ask's while the reader has not dismissed its thread. */
export async function openAnswered(page: Page, askId: string): Promise<void> {
  await page.goto(DONE);
  await selectRow(page, askId);
}

/** The ask's own card in the opened answered ask's pane (`DonePane.tsx`): the Inbox's ask card,
 *  which Change answer turns into its change form. */
export function answerCard(page: Page, askId: string): Locator {
  return inboxPane(page).locator(`[data-answer-card="${askId}"]`);
}

/** The record of the reader's answers and replies on the answered ask `askId` in its opened
 *  pane, newest first, one item each (`DoneRecord`); `kind` keeps the answers or the replies. */
export function answerEntries(page: Page, askId: string, kind?: "answer" | "reply"): Locator {
  const of = kind === undefined ? "" : `[data-done-entry="${kind}"]`;
  return inboxPane(page).locator(`[data-done-record] li[data-answer-row="${askId}"]${of}`);
}

/** Presses Change answer on the answered ask `askId`'s row of Done, which the list draws: the
 *  ask's card opens in its change form in the reading column from `SPLIT_WIDTH`, else in
 *  the row's reading view. Answers that card (`answerCard`). */
export async function pressChangeAnswer(page: Page, askId: string): Promise<Locator> {
  await inboxRow(page, askId).locator(`[data-done-change="${askId}"]`).click();
  return answerCard(page, askId);
}

/** Drags the divider between the list and the pane to `x`, the way a pointer does. Only the
 *  side-by-side layout draws one. */
export async function dragDividerTo(page: Page, x: number): Promise<void> {
  const divider = page.getByTestId("inbox-pane-divider");
  await expect(divider, "the divider between the list and the pane").toBeVisible();
  // The divider is visible, as the line above waited for, so its box is drawn by now.
  const box = await divider.boundingBox();
  if (box === null) throw new Error("the divider between the list and the pane is not drawn");
  const y = box.y + box.height / 2;
  await page.mouse.move(box.x + box.width / 2, y);
  await page.mouse.down();
  await page.mouse.move(x, y, { steps: 8 });
  await page.mouse.up();
}
