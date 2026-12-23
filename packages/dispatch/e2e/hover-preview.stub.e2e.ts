/** @stack stub
 *  The preview card a `dispatch://` reference opens: what it draws, when it opens and closes,
 *  and which pointer gestures must not take it away.
 *
 *  Every row reads the card and the page around it against one fixed answer for the issue it
 *  previews, so each runs against a recording rather than against a harness
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). The phone row stayed in
 *  `hover-preview.e2e.ts`: the `iphone` project runs no stubbed row.
 */
import { expect, type Page } from "@playwright/test";

import {
  REF_PREVIEW_CLOSE_DELAY_MS,
  REF_PREVIEW_OPEN_DELAY_MS,
} from "../web/src/features/refs/ref-preview-timing";
import { seedReference } from "./hover-preview";
import { pauseClock } from "./page-clock";
import { stubbed } from "./stub/stub-test";

const test = stubbed(seedReference);

const DWELL_MS = 1_000;

async function centreInBoard(page: Page, key: string): Promise<void> {
  await page.evaluate((cardKey) => {
    const scroller = document.querySelector<HTMLElement>('[data-testid="board-scroll-container"]');
    const card = document.querySelector<HTMLElement>(`[data-board-card="${cardKey}"]`);
    if (scroller === null || card === null) {
      throw new Error(`the board scroller or the card ${cardKey} is not on the page`);
    }
    const scrollerBox = scroller.getBoundingClientRect();
    const cardBox = card.getBoundingClientRect();
    scroller.scrollLeft +=
      cardBox.left + cardBox.width / 2 - (scrollerBox.left + scrollerBox.width / 2);
  }, key);
}

test("hovering a dispatch:// reference in a comment previews the target issue; Escape closes it", async ({
  page,
  scene,
}, testInfo) => {
  await page.goto(`/issues/${scene.source}/conversation`);
  const turns = page.getByRole("list", { name: "Conversation turns" });
  const link = turns.getByRole("link", { name: "Hover target" });
  await expect(link).toBeVisible();
  await expect(page.getByRole("tooltip")).toHaveCount(0);

  await link.hover();
  const card = page.getByRole("tooltip");
  await expect(card).toBeVisible();
  await expect(card).toContainText(scene.target);
  await expect(card).toContainText("Hover target");
  await expect(card).toContainText("Todo");
  await expect(card).toContainText("P1");
  await expect(card).toContainText("ui");
  const cardId = await card.getAttribute("id");
  expect(cardId).not.toBeNull();
  await expect(link).toHaveAttribute("aria-describedby", cardId ?? "");
  await expect(card.getByRole("link")).toHaveAttribute("href", `/issues/${scene.target}`);
  await page.screenshot({ path: testInfo.outputPath("hover-preview-comment-1280.png") });

  await page.keyboard.press("Escape");
  await expect(card).toHaveCount(0);
  await expect(page).toHaveURL(new RegExp(`/issues/${scene.source}/conversation`));

  await page.mouse.move(0, 0);
  await page.keyboard.press("Tab");
  await link.focus();
  await expect(card).toBeVisible();
  await page.evaluate(() => window.scrollBy(0, 40));
  await expect(card).toBeVisible();
  await link.blur();
  await expect(card).toHaveCount(0);
});

test("hovering a board card previews the issue and moving onto the card keeps it open", async ({
  page,
  scene,
}, testInfo) => {
  await page.clock.install();
  await page.goto("/projects/CORE");
  await page.getByRole("button", { name: "Board" }).click();
  const todo = page.getByRole("region", { name: "Todo" });
  const link = todo.getByRole("link", { name: `${scene.target} Hover target` });
  await expect(link).toBeVisible();
  await centreInBoard(page, scene.target);
  await link.hover();
  const card = page.getByRole("tooltip");
  await page.clock.runFor(REF_PREVIEW_OPEN_DELAY_MS);
  await expect(card).toBeVisible();
  await expect(card).toContainText("Hover target");
  await expect(card).toContainText("The target's spec explains");
  await page.screenshot({ path: testInfo.outputPath("hover-preview-board-1280.png") });

  await page.evaluate(() => {
    document.documentElement.dataset.boardAlive = "yes";
  });
  // The hover above waited for the link to be visible and still, so its box is there.
  const box = await link.boundingBox();
  if (box === null) {
    throw new Error("board card is not visible");
  }
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.down();
  await page.mouse.move(box.x + box.width / 2 + 12, box.y + box.height / 2 + 12, { steps: 4 });
  await expect(card).toHaveCount(0);
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2, { steps: 4 });
  await pauseClock(page);
  await page.mouse.up();
  await expect(page).toHaveURL(/\/projects\/CORE/);
  await expect(page.locator("html")).toHaveAttribute("data-board-alive", "yes");
  await expect(page.getByRole("tooltip")).toHaveCount(0);
  await page.clock.resume();

  await page.mouse.move(0, 0);
  await link.hover();
  await page.clock.runFor(REF_PREVIEW_OPEN_DELAY_MS);
  await expect(card).toBeVisible();
  await pauseClock(page);
  await card.hover();
  await page.clock.runFor(REF_PREVIEW_CLOSE_DELAY_MS * 2);
  await expect(card).toBeVisible();
  await page.clock.resume();
  await card.getByRole("link").click();
  await expect(page).toHaveURL(new RegExp(`/issues/${scene.target}(/|$)`));
  await expect(page.getByRole("tooltip")).toHaveCount(0);
});

test("a card survives a held-button drag that leaves its reference and comes back", async ({
  page,
  scene,
}) => {
  await page.clock.install();
  await page.goto(`/issues/${scene.source}/conversation`);
  const turns = page.getByRole("list", { name: "Conversation turns" });
  const link = turns.getByRole("link", { name: "Hover target" });
  await expect(link).toBeVisible();
  await expect
    .poll(
      async () => {
        await page.clock.runFor(DWELL_MS);
        return turns.getByText("New", { exact: true }).count();
      },
      { intervals: [50, 50, 100, 200, 500] }
    )
    .toBe(0);
  await link.hover();
  const card = page.getByRole("tooltip");
  await page.clock.runFor(REF_PREVIEW_OPEN_DELAY_MS);
  await expect(card).toBeVisible();
  await pauseClock(page);

  // The press lands on the text beside the reference, not on the reference: pressing the link
  // itself starts Chromium's native link drag, which stops delivering boundary events. The
  // press point is inside the turn's own collapsed button, so Chromium paints no selection
  // either - what this pins is the rule the handler reads, a pointer returning to the anchor
  // with a button held, whatever the drag means to the page. The waits above drew the link and
  // the card, and a drawn element has a box, so the link's box is there.
  const box = await link.boundingBox();
  // The card was waited for above as well, so its box is there as the link's is.
  const cardBox = await card.boundingBox();
  if (box === null || cardBox === null) {
    throw new Error("reference or card is not visible");
  }
  const beside = { x: box.x - 8, y: box.y + box.height / 2 };
  await page.mouse.move(beside.x, beside.y);
  await page.mouse.down();
  await page.mouse.move(beside.x, box.y + box.height + 40, { steps: 4 });
  expect(cardBox.x).toBeGreaterThan(beside.x);
  await page.mouse.move(beside.x, beside.y, { steps: 4 });
  await page.mouse.move(box.x + box.width / 2, beside.y, { steps: 4 });
  await expect(card).toBeVisible();
  await page.clock.runFor(REF_PREVIEW_CLOSE_DELAY_MS * 2);
  await expect(card).toBeVisible();
  await page.mouse.up();
});

test("a card survives a held-button move from the card back onto its reference", async ({
  page,
  scene,
}) => {
  await page.clock.install();
  await page.goto(`/issues/${scene.source}/conversation`);
  const turns = page.getByRole("list", { name: "Conversation turns" });
  const link = turns.getByRole("link", { name: "Hover target" });
  await expect(link).toBeVisible();
  await expect
    .poll(
      async () => {
        await page.clock.runFor(DWELL_MS);
        return turns.getByText("New", { exact: true }).count();
      },
      { intervals: [50, 50, 100, 200, 500] }
    )
    .toBe(0);
  await link.hover();
  const card = page.getByRole("tooltip");
  await page.clock.runFor(REF_PREVIEW_OPEN_DELAY_MS);
  await expect(card).toBeVisible();
  await pauseClock(page);

  // The other end of the same zone. The press starts beside the reference, because pressing
  // the card's own link starts Chromium's native link drag and boundary events stop. Reaching
  // that point leaves the zone and arms a close, which the drag's entry onto the card cancels;
  // the step from the card back onto the reference is the crossing under test (`pointerout`
  // from the card naming the anchor, then `pointerover` on the anchor with the button held),
  // and that step must arm nothing. The waits above drew the link and the card, and a drawn
  // element has a box, so the link's box is there.
  const box = await link.boundingBox();
  // The card was waited for above as well, so its box is there as the link's is.
  const cardBox = await card.boundingBox();
  if (box === null || cardBox === null) {
    throw new Error("reference or card is not visible");
  }
  const beside = { x: box.x - 8, y: box.y + box.height / 2 };
  await page.mouse.move(beside.x, beside.y);
  await page.mouse.down();
  await page.mouse.move(beside.x, cardBox.y + cardBox.height / 2, { steps: 4 });
  await page.mouse.move(box.x + box.width / 2, cardBox.y + cardBox.height / 2, { steps: 4 });
  await page.mouse.move(box.x + box.width / 2, cardBox.y + 4, { steps: 2 });
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.clock.runFor(REF_PREVIEW_CLOSE_DELAY_MS * 2);
  await expect(card).toBeVisible();
  await page.mouse.up();
});
