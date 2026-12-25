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
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    row: "a card survives a held-button drag that leaves its reference and comes back",
    request: "GET /api/v1/issues/CORE-2/asks?document={uuid}&include_issue_open=1&state=all",
  },
  {
    project: "stub",
    row: "a card survives a held-button drag that leaves its reference and comes back",
    request: "GET /api/v1/me/replies?issue=CORE-2&state=unread",
  },
  {
    project: "stub",
    row: "a card survives a held-button move from the card back onto its reference",
    request: "GET /api/v1/issues/CORE-2/asks?document={uuid}&include_issue_open=1&state=all",
  },
  {
    project: "stub",
    row: "a card survives a held-button move from the card back onto its reference",
    request: "GET /api/v1/me/replies?issue=CORE-2&state=unread",
  },
  {
    project: "stub",
    row: "hovering a board card previews the issue and moving onto the card keeps it open",
    request: "GET /api/v1/artifacts/{uuid}/blocks",
  },
  {
    project: "stub",
    row: "hovering a board card previews the issue and moving onto the card keeps it open",
    request: "GET /api/v1/issues/CORE-1/asks?document={uuid}&include_issue_open=1&state=all",
  },
  {
    project: "stub",
    row: "hovering a board card previews the issue and moving onto the card keeps it open",
    request: "GET /api/v1/issues/CORE-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "hovering a board card previews the issue and moving onto the card keeps it open",
    request: "GET /api/v1/issues/CORE-1/coverage",
  },
  {
    project: "stub",
    row: "hovering a board card previews the issue and moving onto the card keeps it open",
    request: "GET /api/v1/issues/CORE-1/decisions?view=spec-marks",
  },
  {
    project: "stub",
    row: "hovering a board card previews the issue and moving onto the card keeps it open",
    request: "GET /api/v1/issues/CORE-1/subscribers",
  },
  {
    project: "stub",
    row: "hovering a board card previews the issue and moving onto the card keeps it open",
    request: "GET /api/v1/issues?open=true&project=CORE",
  },
  {
    project: "stub",
    row: "hovering a board card previews the issue and moving onto the card keeps it open",
    request: "GET /api/v1/me/documents/{uuid}/read",
  },
  {
    project: "stub",
    row: "hovering a board card previews the issue and moving onto the card keeps it open",
    request: "GET /api/v1/me/replies?issue=CORE-1&state=unread",
  },
  {
    project: "stub",
    row: "hovering a board card previews the issue and moving onto the card keeps it open",
    request: "GET /api/v2/projects/CORE/issues?limit=50&offset=0&status=needs_review",
  },
  {
    project: "stub",
    row: "hovering a board card previews the issue and moving onto the card keeps it open",
    request: "GET /api/v2/projects/CORE/issues?limit=50&offset=0&status=retro",
  },
  {
    project: "stub",
    row: "hovering a dispatch:// reference in a comment previews the target issue; Escape closes it",
    request: "GET /api/v1/issues/CORE-2/asks?document={uuid}&include_issue_open=1&state=all",
  },
  {
    project: "stub",
    row: "hovering a dispatch:// reference in a comment previews the target issue; Escape closes it",
    request: "GET /api/v1/me/replies?issue=CORE-2&state=unread",
  },
  {
    project: "stub",
    row: "hovering a dispatch:// reference in a comment previews the target issue; Escape closes it",
    request: "PUT /api/v1/me/issues/CORE-2/state",
  }
);

const test = stubbed(seedReference);

test.use({ abortsUnanswered });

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

  const box = await link.boundingBox();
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

  const box = await link.boundingBox();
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
