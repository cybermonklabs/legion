/** @stack real the new card arrives over the live socket; a read-mark write moves under the
 *  reader */
import { createComment, createIssue, createMessage, createProject, putIssueState } from "./api";
import { holdFirstRequest } from "./editor";
import { focusLabel } from "./focus";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const session = {
  actor: { id: "e2e-attention", kind: "session" as const },
  as: "agent" as const,
};

/**
 * The row the reader is on, read the way `ViewportAnchor` reads it: the row nearest the visible
 * centre of the list, probed through `elementFromPoint`. `root` is the list's own labelled box
 * and `item` the attribute each of its rows carries - `data-turn` in the Conversation,
 * `data-event-seq` in the Activity tab.
 */
async function readingAnchor(page: Page, root: string, item: string): Promise<string> {
  const value = await page.evaluate(
    ({ itemAttribute, rootSelector }) => {
      const list = document.querySelector<HTMLElement>(rootSelector);
      if (list === null) {
        return null;
      }
      const rect = list.getBoundingClientRect();
      const x = rect.left + rect.width / 2;
      const y = (Math.max(rect.top, 0) + Math.min(rect.bottom, window.innerHeight)) / 2;
      for (const offset of [0, 8, 16, 24, 32, 40, -8, -16, -24, -32, -40]) {
        const row = document
          .elementFromPoint(x, y + offset)
          ?.closest<HTMLElement>(`[${itemAttribute}]`);
        const found = row?.getAttribute(itemAttribute);
        if (found !== null && found !== undefined && found !== "") {
          return found;
        }
      }
      return null;
    },
    { itemAttribute: item, rootSelector: root }
  );
  expect(value).not.toBeNull();
  return value ?? "";
}

// @pr: A delivery arriving: a new card must not move the Conversation under a reader who scrolled up.
test("a reader scrolled up keeps their Conversation viewport when a new card arrives @pr", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Attention test" });
  for (let index = 0; index < 30; index += 1) {
    await createMessage(issue.key, { body: `Existing message ${index}` }, session);
  }

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByText("Existing message 29")).toBeVisible();
    await page.evaluate(() => window.scrollTo(0, 500));

    const id = await readingAnchor(page, '[aria-label="Conversation"]', "data-turn");
    const anchor = page.locator(`[data-turn="${id}"]`);
    const before = (await anchor.boundingBox())?.y;

    await createMessage(issue.key, { body: "Arrived while reading" }, session);

    await expect(page.getByTestId("jump-to-latest")).toBeVisible();
    await expect(page.getByText("Arrived while reading")).toBeVisible();
    await expect.poll(async () => (await anchor.boundingBox())?.y).toBe(before);
  } finally {
    await context.close();
  }
});

// A newest card taller than the screen stays the card the reader is at while any of it is on the
// screen: `Jump to latest` shows only once all of it has scrolled away, so the pill never covers
// that card's Reply and Pin at its foot (dispatch://INFRA-5200). Read at the card's middle, where
// its head is far above the screen and its foot far below.
test("Jump to latest stays away while any part of a tall newest card is on the screen", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A tall newest card" });
  // Enough older cards under it that the page can scroll the tall card wholly off the screen.
  for (let index = 0; index < 30; index += 1) {
    await createMessage(issue.key, { body: `Older message ${index}` }, session);
  }
  const tall = Array.from({ length: 90 }, (_, line) => `Line ${line} of the tall card.`).join(
    "\n\n"
  );
  await createMessage(issue.key, { body: tall }, session);

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByText("Line 89 of the tall card.")).toBeVisible();
    const pill = page.getByTestId("jump-to-latest");
    const card = page.locator("[data-turn]").first();
    const box = await card.evaluate((element) => {
      const rect = element.getBoundingClientRect();
      return { bottom: rect.bottom + window.scrollY, top: rect.top + window.scrollY };
    });
    const height = await page.evaluate(() => window.innerHeight);
    expect(box.bottom - box.top).toBeGreaterThan(2 * height);

    // Past the card's foot, with the older cards on the screen: the pill shows.
    await page.evaluate((y) => window.scrollTo(0, y), box.bottom + 40);
    expect(await page.evaluate(() => window.scrollY)).toBeGreaterThan(box.bottom);
    await expect(pill).toBeVisible();
    // At the card's middle its head is off the screen and its foot below it: the card is the
    // reader's, and the pill goes.
    await page.evaluate((y) => window.scrollTo(0, y), (box.top + box.bottom - height) / 2);
    await expect(pill).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("a reader at the Conversation top follows a new card", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Attention test" });
  for (let index = 0; index < 30; index += 1) {
    await createMessage(issue.key, { body: `Existing message ${index}` }, session);
  }

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByText("Existing message 29")).toBeVisible();
    await page.evaluate(() => window.scrollTo(0, 0));

    await createMessage(issue.key, { body: "Arrived at the top" }, session);

    const arrived = page.getByText("Arrived at the top", { exact: true });
    await expect(arrived).toBeVisible();
    const box = await arrived.boundingBox();
    expect(box).not.toBeNull();
    expect(box?.y ?? -1).toBeGreaterThanOrEqual(0);
    expect((box?.y ?? 0) + (box?.height ?? 0)).toBeLessThanOrEqual(
      await page.evaluate(() => window.innerHeight)
    );
  } finally {
    await context.close();
  }
});

// Paging is the Activity tab's: the Conversation reads each of its three lists whole and offers
// no `Load older` at all. Older events land beneath the rows already on screen, so the row the
// reader is on does not move.
test("loading older Activity rows keeps the reader anchor", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Older events" });
  // One more than the Activity tab's 200-row page (`ActivityTab.tsx`), so a second page exists.
  for (let index = 0; index < 205; index += 1) {
    await createMessage(issue.key, { body: `Older message ${index}` }, session);
  }

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByRole("button", { name: "Load older" })).toHaveCount(0);

    await page.goto(`/issues/${issue.key}/activity`);
    const loadOlder = page.getByRole("button", { name: "Load older" });
    await expect(loadOlder).toBeVisible();
    await loadOlder.scrollIntoViewIfNeeded();
    await page.evaluate(
      () =>
        new Promise<void>((resolve) => {
          requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
        })
    );
    const loadOlderBox = await loadOlder.boundingBox();
    expect(loadOlderBox).not.toBeNull();
    expect(loadOlderBox?.y ?? -1).toBeGreaterThanOrEqual(0);
    expect((loadOlderBox?.y ?? 0) + (loadOlderBox?.height ?? 0)).toBeLessThanOrEqual(
      await page.evaluate(() => window.innerHeight)
    );

    const sequence = await readingAnchor(page, '[aria-label="Issue activity"]', "data-event-seq");
    const anchor = page.locator(`[data-event-seq="${sequence}"]`);
    const before = (await anchor.boundingBox())?.y;
    await loadOlder.click();

    // An Activity row reads the event's description, not a message's body, so the proof the
    // older page landed is the oldest row of all: the issue's own creation, which only the
    // page beneath the first 200 holds.
    await expect(
      page
        .getByRole("list", { name: "Issue activity" })
        .getByRole("listitem")
        .filter({ hasText: "created the issue" })
    ).toHaveCount(1);
    await expect.poll(async () => (await anchor.boundingBox())?.y).toBe(before);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): Write enough real events to cross the Activity tab's 200-row page boundary.
test("Load older keeps the focus while the older Activity rows are read", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Older events" });
  for (let index = 0; index < 200; index += 1) {
    await createMessage(issue.key, { body: `Older message ${index}` }, session);
  }

  const { held } = await holdFirstRequest(
    page,
    new RegExp(`/api/v1/issues/${issue.key}/events\\?(?:[^#]*&)?before=\\d+(?:&|$)`, "u"),
    { method: "GET" }
  );
  await page.goto(`/issues/${issue.key}/activity`);
  const activity = page.getByRole("list", { name: "Issue activity" });
  const events = activity.locator("[data-event-seq]");
  const created = events.filter({ hasText: "created the issue" });
  const older = page
    .getByRole("region", { name: "Activity", exact: true })
    .getByRole("button", { name: /^(?:Load older|Loading…)$/u });
  await expect(events).toHaveCount(200);
  await expect(created).toHaveCount(0);
  await events.last().getByRole("button", { name: "Pin", exact: true }).focus();
  await page.keyboard.press("Tab");
  await expect(older).toHaveText("Load older");
  await expect(older).toBeFocused();
  await page.keyboard.press("Enter");

  const read = await held;
  await expect(older).toHaveText("Loading…");
  await expect.poll(() => focusLabel(older, "Load older")).toBe("Load older");
  await expect(older).toHaveAttribute("aria-disabled", "true");
  await read.continue();
  await expect(created).toBeVisible();
});

// The read mark is the Conversation's, and the only thing it draws is each card's own `New`:
// a mark that moves adds or removes a row above every unread card, so the reader's own card has
// to stay where it was. The reader is parked over a gap between two cards, where
// `ViewportAnchor`'s probe has to fall back to the card below.
async function verifyGapDetection(
  browser: Parameters<typeof asUser>[0],
  viewport?: { height: number; width: number }
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Attention test" });
  for (let index = 0; index < 20; index += 1) {
    await createComment(issue.key, { body: `Gap comment ${index}` }, session);
  }
  // Seed below the head so every comment starts unread.
  let readMark = await putIssueState(issue.key, { last_read_seq: 0 });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    if (viewport !== undefined) {
      await page.setViewportSize(viewport);
    }
    // Keep the tab's own dwell from moving the mark before the reader is parked. The test
    // writes the next mark from outside the page.
    await page.route(`**/api/v1/me/issues/${issue.key}/state`, async (route) => {
      if (route.request().method() !== "PUT") {
        await route.fallback();
        return;
      }
      await route.fulfill({ json: readMark });
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByText("Gap comment 19")).toBeVisible();
    const turns = page.getByRole("list", { name: "Conversation turns" });
    await expect(turns.getByText("New", { exact: true })).toHaveCount(20);
    await expect(turns.locator(":scope > li").filter({ hasText: /Gap comment \d+/ })).toHaveCount(
      20
    );

    // The count above drew all twenty cards, so the gaps measured here are the whole list's.
    const gap = await page.evaluate(() => {
      const conversation = document.querySelector('[aria-label="Conversation"]');
      if (conversation === null) {
        return null;
      }
      const cards = [
        ...document.querySelectorAll<HTMLElement>('[aria-label="Conversation turns"] > li'),
      ];
      const gaps = [];
      for (let index = 0; index < cards.length - 1; index += 1) {
        const upper = cards[index]?.getBoundingClientRect();
        const lower = cards[index + 1]?.getBoundingClientRect();
        if (upper !== undefined && lower !== undefined && lower.top > upper.bottom) {
          gaps.push({
            gapMidPage: (upper.bottom + lower.top) / 2 + window.scrollY,
            index,
            lowerId: cards[index + 1]?.getAttribute("data-turn"),
          });
        }
      }
      if (gaps.length === 0) {
        return null;
      }
      const middle = cards.length / 2;
      gaps.sort((left, right) => Math.abs(left.index - middle) - Math.abs(right.index - middle));
      return gaps[0];
    });
    expect(gap).not.toBeNull();
    if (gap === null || gap.lowerId === undefined || gap.lowerId === null) {
      throw new Error("no gap found between adjacent Conversation cards");
    }

    await page.evaluate(
      (midPage) => window.scrollTo(0, midPage - window.innerHeight / 2),
      gap.gapMidPage
    );
    // The column holds the cards waited for above, and the scroll above ran in the page before
    // this read, so the box read here is the column's as it now stands.
    const conversationCenter = await page.evaluate(() => {
      const conversation = document.querySelector('[aria-label="Conversation"]');
      if (conversation === null) {
        return null;
      }
      const rect = conversation.getBoundingClientRect();
      const x = rect.left + rect.width / 2;
      const visibleTop = Math.max(rect.top, 0);
      const visibleBottom = Math.min(rect.bottom, window.innerHeight);
      return { x, y: (visibleTop + visibleBottom) / 2 };
    });
    expect(conversationCenter).not.toBeNull();
    if (conversationCenter === null) {
      throw new Error("could not locate the Conversation column");
    }
    const centerHitsCard = await page.evaluate((point) => {
      const element = document.elementFromPoint(point.x, point.y);
      return element !== null && element.closest("[data-turn]") !== null;
    }, conversationCenter);
    expect(centerHitsCard).toBe(false);

    const lowerCard = page.locator(`[data-turn="${gap.lowerId}"]`);
    const before = (await lowerCard.boundingBox())?.y;
    expect(before, "the card below the gap has no box").toBeDefined();
    // Move the mark past the head, so the `New` rows go. Refocus makes the page read the mark.
    readMark = await putIssueState(issue.key, { last_read_seq: 10_000 });
    await page.evaluate(() => {
      const now = Date.now();
      Date.now = () => now + 31_000;
      window.dispatchEvent(new Event("visibilitychange"));
      window.dispatchEvent(new Event("focus"));
    });

    await expect(turns.getByText("New", { exact: true })).toHaveCount(0);
    await expect.poll(async () => (await lowerCard.boundingBox())?.y).toBe(before);
  } finally {
    await context.close();
  }
}

test("a read mark moving under a reader parked in a Conversation gap keeps the lower card fixed", async ({
  browser,
}) => {
  await verifyGapDetection(browser);
});

test("a read mark moving in a narrow Conversation keeps the lower card fixed", async ({
  browser,
}) => {
  await verifyGapDetection(browser, { height: 1024, width: 768 });
});
