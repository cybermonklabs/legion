import { expect, type Locator, type Page } from "@playwright/test";

import { hasReadingPane } from "./reading-pane";
import { expandedState, settledState } from "./settled";

/**
 * The Inbox's reading column and, below the split width, its phone layout's reading view, for
 * the specs that drive the Inbox at whatever width their project gives them.
 *
 * The Inbox page draws short rows in `inbox-list` at every width: beside the column a row keeps
 * its checkbox, its owner link, a kind badge, the question's first line and its age, and on the
 * phone layout its checkbox, who wrote, its key, its age and two lines of its text. The row the
 * reader picks shows its own surface - its document, or its card - in `inbox-pane`, whose head
 * carries that question's Snooze, its priority and its "Assign to me". From `SPLIT_WIDTH`
 * (`e2e/reading-pane.ts`) that pane is a column beside the list, a row is always selected, and the
 * selected row carries `data-inbox-selected="true"`. Below it a row the reader opens is read in
 * `inbox-reading-view` in place of the list and its header, which stay hidden until the view's
 * own Back (or the browser's Back) brings them back at that row, and the head's controls are
 * under the view's More. The drawer, at any width, is the list of cards it has always been: each
 * row holds its own card and its own controls.
 *
 * Each helper reads which of the two this page is drawing off the viewport, so one spec row runs
 * under `chromium` (1280 px, the column on) and `iphone` (390 px, the reading view).
 */

/** The list column, which is the whole Inbox where no row is open below the column's width. */
export function inboxList(page: Page): Locator {
  return page.getByTestId("inbox-list");
}

/** The open row's surface: the reading column, or below its width the reading view's body.
 *  Absent while no row is open, and in the drawer. */
export function inboxPane(page: Page): Locator {
  return page.getByTestId("inbox-pane");
}

/** On the phone layout, the open row's reading view: its strip, with Back, over `inboxPane`. */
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
 */
export async function selectRow(page: Page, askId: string): Promise<void> {
  const row = inboxRow(page, askId);
  if (hasReadingPane(page)) {
    await row.locator("time").first().click();
    await expect(row).toHaveAttribute("data-inbox-selected", "true");
    return;
  }
  // Below the split width the page draws its phone layout, and React switches to it a frame or
  // two after the window shrinks: until it has, the list still stands beside the reading column
  // and the row is still visible in it, so the state read here would be the old layout's. A
  // click aimed at the row then landed on a row the switch hid a millisecond later, and waited
  // out its whole timeout (`inbox-approval-message.e2e.ts`, the keeps run at `ce373ed7`). The
  // page is in its phone layout once a reading view stands over the list, or once the column
  // has gone from beside it.
  await expect
    .poll(
      async () => (await readingView(page).isVisible()) || !(await inboxPane(page).isVisible()),
      {
        intervals: [20, 50, 100, 100, 500],
        message: `the Inbox still draws its reading column beside the list below the split width, before ${askId} is opened`,
      }
    )
    .toBe(true);
  const open = readingView(page).and(page.locator(`[data-inbox-reading-row="${askId}"]`));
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
 *  its Snooze and the owner link beside them, a thread's Open page, copy button and Dismiss. A
 *  question's head is the card's own (`[data-ask-card-head]`, `AskFrameHead`); every other row's
 *  is the column's `header`, and the pane draws one of the two. In the pane at either width; on
 *  the phone layout under the reading view's More, which this presses open when it is closed.
 *  The strip that holds More slides away while the item is scrolled down, so this scrolls the
 *  item up a little first, as a reader does to bring it back. */
export async function headControls(page: Page): Promise<Locator> {
  if (hasReadingPane(page)) {
    return inboxPane(page).locator("header, [data-ask-card-head]").first();
  }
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
    await more.click();
  }
  await expect(more).toHaveAttribute("aria-expanded", "true");
  return readingView(page).locator("[data-inbox-more-menu] header");
}

/** A question's own head (`headControls`), once its row is picked. */
export async function askControls(page: Page, askId: string): Promise<Locator> {
  await selectRow(page, askId);
  return headControls(page);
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

/** The box the Inbox's rows scroll in: the list column, which scrolls in itself beside the
 *  reading column, and the window where the list is the whole page. */
export function listScrollTop(page: Page): Promise<number> {
  return page.evaluate(() => {
    const list = document.querySelector<HTMLElement>('[data-testid="inbox-list"]');
    return list !== null && list.scrollHeight > list.clientHeight ? list.scrollTop : window.scrollY;
  });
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
