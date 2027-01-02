/** @stack real the new card arrives over the live socket; a read-mark write moves under the
 *  reader */
import { createComment, createIssue, createMessage, createProject, putIssueState } from "./api";
import { holdFirstRequest, openedTurnThread } from "./editor";
import { focusLabel, frameAndTask } from "./focus";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, type Route, test } from "./test";
import { asUser } from "./users";

const session = {
  actor: { id: "e2e-attention", kind: "session" as const },
  as: "agent" as const,
};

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

function olderEventsOf(issueKey: string): RegExp {
  return new RegExp(`/api/v1/issues/${issueKey}/events\\?(?:[^#]*&)?before=\\d+(?:&|$)`, "u");
}

async function showControlAtEnd(page: Page, control: Locator): Promise<void> {
  await settledValue("the control at the end of the Activity list", async () => {
    await control.scrollIntoViewIfNeeded();
    await frameAndTask(page);
    return control.boundingBox();
  });
  await expect(control).toBeInViewport({ ratio: 1 });
}

test("a reader scrolled up keeps their Conversation viewport when a new card arrives", async ({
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

test("Jump to latest stays away while any part of a tall newest card is on the screen", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A tall newest card" });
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
    const thread = await openedTurnThread(page, card);
    await expect(thread.getByText("Line 89 of the tall card.", { exact: true })).toBeVisible();
    const box = await card.evaluate((element) => {
      const rect = element.getBoundingClientRect();
      return { bottom: rect.bottom + window.scrollY, top: rect.top + window.scrollY };
    });
    const height = await page.evaluate(() => window.innerHeight);
    expect(box.bottom - box.top).toBeGreaterThan(2 * height);

    await page.evaluate((y) => window.scrollTo(0, y), box.bottom + 40);
    expect(await page.evaluate(() => window.scrollY)).toBeGreaterThan(box.bottom);
    await expect(pill).toBeVisible();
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

// SLOW(>=2s): Write enough real events to cross the Activity tab's 200-row page boundary.
test("loading older Activity rows keeps the reader anchor", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Older events" });
  for (let index = 0; index < 205; index += 1) {
    await createMessage(issue.key, { body: `Older message ${index}` }, session);
  }

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByRole("button", { name: "Load older" })).toHaveCount(0);

    const { held } = await holdFirstRequest(page, olderEventsOf(issue.key), { method: "GET" });
    await page.goto(`/issues/${issue.key}/activity`);
    await showControlAtEnd(page, page.getByRole("button", { name: /^(?:Load older|Loading…)$/u }));
    const read = await held;

    const sequence = await readingAnchor(page, '[aria-label="Issue activity"]', "data-event-seq");
    const anchor = page.locator(`[data-event-seq="${sequence}"]`);
    const before = (await anchor.boundingBox())?.y;
    await read.continue();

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

  for (const { above, options, reader } of [
    { above: 24, options: {}, reader: "a reader just above the page's end" },
    {
      above: 0,
      options: { hasTouch: true, isMobile: true, viewport: { height: 844, width: 390 } },
      reader: "a reader on a phone",
    },
  ]) {
    const readerContext = await asUser(browser, "alice", options);
    try {
      const page = await readerContext.newPage();
      const refuse = (route: Route) =>
        route.fulfill({ body: JSON.stringify({ error: "the log is down" }), status: 500 });
      await page.route(olderEventsOf(issue.key), refuse);
      await page.goto(`/issues/${issue.key}/activity`);
      const activity = page.getByRole("region", { name: "Activity", exact: true });
      await showControlAtEnd(
        page,
        activity.getByRole("button", { name: /^(?:Load older|Loading…|Retry)$/u })
      );
      const retry = activity.getByRole("button", { name: "Retry", exact: true });
      await expect(retry, reader).toBeVisible();
      await showControlAtEnd(page, retry);
      await page.evaluate((by) => window.scrollBy(0, -by), above);
      await expect(retry).toBeInViewport({ ratio: 1 });

      const rows = page.locator("[data-event-seq]");
      const oldest = Number(await rows.last().getAttribute("data-event-seq"));
      const anchor = page.locator(`[data-event-seq="${oldest}"]`);
      const added = page.locator(`[data-event-seq="${oldest - 1}"]`);
      const before = (await anchor.boundingBox())?.y;
      await page.unroute(olderEventsOf(issue.key), refuse);
      await retry.click();

      await expect(rows.filter({ hasText: "created the issue" }), reader).toHaveCount(1);
      const focused = anchor.or(added).locator(":focus");
      await expect(focused, `${reader}: the last row before, or the first added`).toBeInViewport({
        ratio: 1,
      });
      expect((await anchor.boundingBox())?.y, reader).toBe(before);
    } finally {
      await readerContext.close();
    }
  }
});

// SLOW(>=2s): Write enough real events to cross the Activity tab's 200-row page boundary.
test("Load older keeps the focus while the older Activity rows are read, and hands it to the first of them", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Older events" });
  for (let index = 0; index < 200; index += 1) {
    await createMessage(issue.key, { body: `Older message ${index}` }, session);
  }

  const { held } = await holdFirstRequest(page, olderEventsOf(issue.key), { method: "GET" });
  await page.goto(`/issues/${issue.key}/activity`);
  const activity = page.getByRole("list", { name: "Issue activity" });
  const events = activity.locator("[data-event-seq]");
  const created = events.filter({ hasText: "created the issue" });
  const older = page
    .getByRole("region", { name: "Activity", exact: true })
    .getByRole("button", { name: /^(?:Load older|Loading…)$/u });
  await showControlAtEnd(page, older);
  const read = await held;
  await expect(events.last(), "the first page holds 200 of the 201 events").toHaveAttribute(
    "data-event-seq",
    "2"
  );
  await expect(created).toHaveCount(0);
  await events.last().getByRole("button", { name: "Pin", exact: true }).focus();
  await page.keyboard.press("Tab");
  await expect(older).toHaveText("Loading…");
  await expect.poll(() => focusLabel(older, "Load older")).toBe("Load older");
  await expect(older).toHaveAttribute("aria-disabled", "true");
  await read.continue();
  await expect(created).toBeVisible();
  await expect(older, "the last page takes the control away").toHaveCount(0);
  await expect(
    created.getByRole("button", { name: "Pin", exact: true }),
    "the first older event takes the focus"
  ).toBeFocused();

  // A reload keeps the reader's place, and the end of the list reads the older page by itself.
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.reload();
  await expect(older).toHaveText("Load older");
  await page.context().setOffline(true);
  await older.press("Enter");
  await expect(older).toHaveText("Loading…");
  await expect(older).toHaveAttribute("aria-disabled", "true");
  await expect(older).toBeFocused();
  await expect(created).toHaveCount(0);
  await page.context().setOffline(false);
  await expect(created).toBeVisible();
  await expect(events.locator(":focus"), "the focus was lost with Load older").toBeVisible();
});

async function verifyGapDetection(
  browser: Parameters<typeof asUser>[0],
  viewport?: { height: number; width: number }
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Attention test" });
  for (let index = 0; index < 20; index += 1) {
    await createComment(issue.key, { body: `Gap comment ${index}` }, session);
  }
  await putIssueState(issue.key, { last_read_seq: 10_000 });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    if (viewport !== undefined) {
      await page.setViewportSize(viewport);
    }
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByText("Gap comment 19")).toBeVisible();
    const turns = page.getByRole("list", { name: "Conversation turns" });
    await expect(turns.getByText("New", { exact: true })).toHaveCount(0);
    await expect(turns.locator(":scope > li").filter({ hasText: /Gap comment \d+/ })).toHaveCount(
      20
    );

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
    await putIssueState(issue.key, { last_read_seq: 0 });
    await page.evaluate(() => {
      const now = Date.now();
      Date.now = () => now + 31_000;
      window.dispatchEvent(new Event("visibilitychange"));
      window.dispatchEvent(new Event("focus"));
    });

    await expect(lowerCard.getByText("New", { exact: true })).toHaveCount(1);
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
