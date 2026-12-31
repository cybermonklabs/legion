import { expect, type Locator, type Page } from "@playwright/test";

import { hasItemStrip, hasReadingPane } from "./reading-pane";
import { clickExpandedControl, expandedState, settledState } from "./settled";

export function inboxList(within: Page | Locator): Locator {
  return within.getByTestId("inbox-list");
}

export function inboxPane(page: Page): Locator {
  return page.getByTestId("inbox-pane");
}

export async function columnWidths(page: Page): Promise<{ list: number; pane: number }> {
  const list = inboxList(page);
  const [listBox, paneBox, reach] = await Promise.all([
    list.boundingBox(),
    inboxPane(page).boundingBox(),
    list.evaluate((element) => Number.parseFloat(getComputedStyle(element).marginLeft)),
  ]);
  if (listBox === null || paneBox === null) throw new Error("the Inbox drew one column");
  return { list: listBox.width + reach, pane: paneBox.width };
}

export async function expectOpeningWidths(page: Page): Promise<{ list: number; pane: number }> {
  const opened = await columnWidths(page);
  expect(opened.list, "the list's width as it opens").toBeLessThanOrEqual(521);
  expect(opened.pane, "the pane's width as it opens").toBeGreaterThanOrEqual(479);
  expect(
    opened.list >= 519 || opened.pane <= 481,
    `the list (${opened.list} px) is at its default or the pane (${opened.pane} px) at its minimum`
  ).toBe(true);
  return opened;
}

export function readingView(page: Page): Locator {
  return page.getByTestId("inbox-reading-view");
}

export function readingViewOf(page: Page, id: string): Locator {
  return readingView(page).and(page.locator(`[data-inbox-reading-row="${id}"]`));
}

export function paneScroller(page: Page): Locator {
  return inboxPane(page).getByTestId("inbox-pane-scroller");
}

export function inboxRow(page: Page, askId: string): Locator {
  return page.locator(`[data-inbox-row="${askId}"]`);
}

async function markSquare(page: Page, askId: string) {
  return page
    .locator(`[data-inbox-row="${askId}"] [role="checkbox"]`)
    .evaluate((box: HTMLElement) => {
      box.scrollIntoView({ block: "center" });
      const label = box.closest("label");
      const rect = box.getBoundingClientRect();
      const x = Math.round(rect.left + rect.width / 2);
      const y = Math.round(rect.top + rect.height / 2);
      const takes = (atX: number, atY: number) => {
        const hit = document.elementFromPoint(atX, atY);
        return hit !== null && label?.contains(hit) === true;
      };
      if (!takes(x, y)) return { covered: false, height: 0, width: 0 };
      const reach = (dx: number, dy: number) => {
        let step = 0;
        while (step < 60 && takes(x + (step + 1) * dx, y + (step + 1) * dy)) step += 1;
        return step;
      };
      const left = reach(-1, 0);
      const right = reach(1, 0);
      const up = reach(0, -1);
      const down = reach(0, 1);
      let covered = true;
      for (let column = 0; column <= 4; column += 1) {
        for (let line = 0; line <= 4; line += 1) {
          const atX = x - left + ((left + right) * column) / 4;
          const atY = y - up + ((up + down) * line) / 4;
          covered &&= takes(Math.round(atX), Math.round(atY));
        }
      }
      return { covered, height: up + down + 1, width: left + right + 1 };
    });
}

export async function expectMarkSquare(page: Page, askId: string, where: string): Promise<void> {
  const square = await markSquare(page, askId);
  expect(square.width, `the square's width ${where}`).toBeGreaterThanOrEqual(44);
  expect(square.height, `the square's height ${where}`).toBeGreaterThanOrEqual(44);
  expect(square.covered, `every point of the square ${where}`).toBe(true);
}

export function selectedRow(page: Page): Locator {
  return inboxList(page).locator('[data-inbox-selected="true"]');
}

export async function selectRow(page: Page, askId: string): Promise<void> {
  const row = inboxRow(page, askId);
  if (hasReadingPane(page)) {
    await expect(inboxPane(page)).toBeVisible();
    await expect(selectedRow(page)).toHaveCount(1);
    await row.locator("time").first().click();
    await expect(row).toHaveAttribute("data-inbox-selected", "true");
    return;
  }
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

export async function backToList(page: Page): Promise<void> {
  if (hasReadingPane(page)) return;
  await expect(readingView(page)).toBeVisible();
  await readingView(page)
    .getByRole("button", { exact: true, name: "Back to the Inbox list" })
    .click();
  await expect(readingView(page)).toHaveCount(0);
  await expect(inboxList(page)).toBeVisible();
}

export async function askCard(page: Page, askId: string): Promise<Locator> {
  await selectRow(page, askId);
  return inboxPane(page).getByTestId(`ask-${askId}`);
}

export async function headControls(page: Page): Promise<Locator> {
  if (!hasItemStrip(page)) return inboxPane(page).locator("header").first();
  const item = page.locator("[data-inbox-reading-row]");
  const more = item.getByRole("button", { exact: true, name: "More" });
  if ((await expandedState("the reading view's More", more)) === "shut") {
    const strip = item.locator("[data-inbox-reading-bar]");
    const place = await settledState("the reading view's strip", [
      ["away", item.locator("[data-inbox-reading-bar][data-inbox-strip-hidden]")],
      ["shown", item.locator("[data-inbox-reading-bar]:not([data-inbox-strip-hidden])")],
    ]);
    if (place === "away") {
      await paneScroller(page).evaluate((scroller) => scroller.scrollBy(0, -8));
      await expect(strip).not.toHaveAttribute("data-inbox-strip-hidden", "");
    }
    await clickExpandedControl("the reading view's More", more, "open");
  }
  return item.locator("[data-inbox-more-menu] header");
}

export async function askControls(page: Page, askId: string): Promise<Locator> {
  await selectRow(page, askId);
  return headControls(page);
}

export function listScrollTop(page: Page): Promise<number> {
  return page.evaluate(() => {
    const list = document.querySelector<HTMLElement>('[data-testid="inbox-list"]');
    return list !== null && list.scrollHeight > list.clientHeight ? list.scrollTop : window.scrollY;
  });
}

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

export const DONE = "/?show=done";

export async function openAnswered(page: Page, askId: string): Promise<void> {
  await page.goto(DONE);
  await selectRow(page, askId);
}

export function answerCard(page: Page, askId: string): Locator {
  return inboxPane(page).locator(`[data-answer-card="${askId}"]`);
}

export function answerEntries(page: Page, askId: string, kind?: "answer" | "reply"): Locator {
  const of = kind === undefined ? "" : `[data-done-entry="${kind}"]`;
  return inboxPane(page).locator(`[data-done-record] li[data-answer-row="${askId}"]${of}`);
}

export async function pressChangeAnswer(page: Page, askId: string): Promise<Locator> {
  await inboxRow(page, askId).locator(`[data-done-change="${askId}"]`).click();
  return answerCard(page, askId);
}

export async function dragDividerTo(page: Page, x: number): Promise<void> {
  const divider = page.getByTestId("inbox-pane-divider");
  await expect(divider, "the divider between the list and the pane").toBeVisible();
  const box = await divider.boundingBox();
  if (box === null) throw new Error("the divider between the list and the pane is not drawn");
  const y = box.y + box.height / 2;
  await page.mouse.move(box.x + box.width / 2, y);
  await page.mouse.down();
  await page.mouse.move(x, y, { steps: 8 });
  await page.mouse.up();
}
