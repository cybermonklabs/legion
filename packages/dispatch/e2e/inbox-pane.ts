import { expect, type Locator, type Page } from "@playwright/test";

import { nextFrames } from "./frames";
import { hasReadingPane } from "./reading-pane";
import { settledState } from "./settled";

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

export async function firstWordPlace(
  pane: Locator,
  line: string
): Promise<{ left: number; top: number }> {
  return pane.evaluate((frame, shown) => {
    const texts = document.createTreeWalker(frame, NodeFilter.SHOW_TEXT);
    for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
      if (!text.nodeValue?.startsWith(shown)) continue;
      if (text.parentElement?.closest(".sr-only") != null) continue;
      const word = document.createRange();
      word.setStart(text, 0);
      word.setEnd(text, shown.indexOf(" "));
      const { left, top } = word.getBoundingClientRect();
      return { left, top };
    }
    throw new Error(`"${shown}" is not drawn`);
  }, line);
}

export function paneScroller(page: Page): Locator {
  return inboxPane(page).getByTestId("inbox-pane-scroller");
}

export function inboxRow(page: Page, askId: string): Locator {
  return page.locator(`[data-inbox-row="${askId}"]`);
}

async function markSquare(page: Page, askId: string) {
  return inboxRow(page, askId)
    .locator('[role="checkbox"]')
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
  const age = row.locator('time[data-list-part="age"]').first();
  if (hasReadingPane(page)) {
    await expect(inboxPane(page)).toBeVisible();
    await expect(selectedRow(page)).toHaveCount(1);
    await age.click();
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
  await age.click();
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
  const card = (hasReadingPane(page) ? inboxPane(page) : readingView(page))
    .locator("article[data-ask-card], article[data-inbox-thread-card]")
    .first();
  await expect(card, "the open card").toBeVisible();
  return card;
}

export async function askControls(page: Page, askId: string): Promise<Locator> {
  await selectRow(page, askId);
  return headControls(page);
}

export function headMenu(page: Page): Locator {
  return page.getByRole("menu", { name: /^More/ });
}

export async function cardMute(
  card: Locator,
  place: "head" | "More",
  name: string | RegExp = /^Mute: /u
): Promise<Locator> {
  const inHead = card.locator("[data-ask-card-head]").first().getByRole("button", { name });
  if (place === "head") {
    await expect(inHead, "Mute in the card's head band").toBeVisible();
    return inHead;
  }
  await expect(inHead, "the card's head band draws no Mute").toHaveCount(0);
  return (await openCardMore(card)).getByRole("menuitem", { name });
}

export async function openCardMore(card: Locator): Promise<Locator> {
  const head = card.locator("[data-ask-card-head]").first();
  const more = head.locator("[data-ask-more]");
  const menu = headMenu(card.page());
  if ((await more.getAttribute("aria-expanded")) !== "true") await more.click();
  await expect(more, "the card head's More").toHaveAttribute("aria-expanded", "true");
  await expect(menu, "the card head's More menu").toBeVisible();
  return menu;
}

export async function openFootConversation(scope: Locator): Promise<void> {
  const line = scope.locator("[data-foot-line]");
  await expect(line, "the conversation's line in the foot").toBeVisible();
  await expect
    .poll(
      () =>
        line.evaluate(
          (button) =>
            button
              .closest("[data-held-foot-slot]")
              ?.parentElement?.querySelector(
                ':scope > [data-inbox-pane-scroller] [aria-busy="true"]'
              ) == null
        ),
      { message: "the item is drawn, so its conversation is open or folded by the rule" }
    )
    .toBe(true);
  await nextFrames(line.page());
  if ((await line.getAttribute("aria-expanded")) !== "true") await line.click();
  await expect(line, "the conversation in the foot is open").toHaveAttribute(
    "aria-expanded",
    "true"
  );
}

export async function assignInMore(card: Locator, issueKey: string): Promise<Locator> {
  const menu = await openCardMore(card);
  return menu.getByRole("menuitem", { exact: true, name: `Assign ${issueKey} to me` });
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
