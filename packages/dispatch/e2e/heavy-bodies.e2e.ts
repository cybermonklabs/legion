/** @stack real its claim is a wall-clock time, so it runs one row at a time in the -alone projects
 *  and in no other */

import { markdownWorkerThreshold } from "../web/src/features/refs/markdown-worker-threshold";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  getIssue,
  putIssueState,
} from "./api";
import { openedTurnThread } from "./editor";
import {
  bracketRun,
  calloutBracketRun,
  lazyQuote,
  markerChain,
  nestedThenBlankLines,
  nestedThenTextLines,
  padTo,
  plainList,
} from "./heavy-bodies";
import { expectSettled, markdownBody } from "./heavy-bodies-page";
import { expectUnderTheBound, measureDraw, record } from "./main-thread-hold";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

declare global {
  interface Window {
    __heavyBodiesReaderScrolled?: number;
    __heavyBodiesBatches?: number[];
    __heavyBodiesJumpPlaced?: number;
    __heavyBodiesPressedAt?: number;
  }
}

const agent = {
  actor: { id: "e2e-heavy-bodies-agent", kind: "session" as const },
  as: "agent" as const,
};

const fillingBody = "[data-markdown-pending]";

const subThresholdItems = Math.ceil((markdownWorkerThreshold - 1) / "- x\n".length);

const deepestListLevels = 50;

function deepestNesting(element: Locator, selector: string): Promise<number> {
  return element.evaluate((root, nested) => {
    let deepest = 0;
    for (const node of root.querySelectorAll(nested)) {
      let depth = 0;
      for (let step: Element | null = node; step !== null; step = step.parentElement) {
        if (step.matches(nested)) {
          depth += 1;
        }
        if (step === root) {
          break;
        }
      }
      deepest = Math.max(deepest, depth);
    }
    return deepest;
  }, selector);
}

function textLength(element: Locator): Promise<number> {
  return element.evaluate((node) => node.textContent?.length ?? 0);
}

async function watchTheFill(page: Page): Promise<void> {
  await page.addInitScript((filling) => {
    const batches: number[] = [];
    window.__heavyBodiesBatches = batches;
    new MutationObserver((records) => {
      for (const record of records) {
        if (
          record.addedNodes.length > 0 &&
          record.target instanceof Element &&
          record.target.closest(filling) !== null
        ) {
          batches.push(Date.now());
          return;
        }
      }
    }).observe(document, { childList: true, subtree: true });
  }, fillingBody);
}

function batchesOfTheFill(page: Page): Promise<readonly number[]> {
  return page.evaluate(() => window.__heavyBodiesBatches ?? []);
}

async function probeThePlace(page: Page): Promise<void> {
  await page.addInitScript((filling) => {
    const log: unknown[] = [];
    (window as unknown as { __placeLog: unknown[] }).__placeLog = log;
    const turns = () => document.querySelectorAll('[data-turn^="comment:"]');
    const at = () => turns()[turns().length - 1]?.getBoundingClientRect().top;
    const items = () => turns()[0]?.querySelectorAll("[data-reply] li").length ?? 0;
    const t = () => Math.round(performance.now());
    const real = window.scrollBy.bind(window);
    window.scrollBy = ((x: number, y: number) => {
      const before = window.scrollY;
      const from = at();
      real(x, y);
      const stack = (new Error("x").stack ?? "").split("\n").slice(1, 5).map((l) => l.trim().slice(-60));
      log.push(["by", t(), y, window.scrollY - before, from, at(), items(), log.length < 40 ? stack : ""]);
    }) as typeof window.scrollBy;
    window.addEventListener(
      "scroll",
      (event) => {
        log.push(["scroll", t(), event.target === document, window.scrollY, at(), items()]);
      },
      true
    );
    let last = "";
    const frame = () => {
      const now = JSON.stringify([window.scrollY, at(), items()]);
      if (now !== last) {
        last = now;
        const card = turns()[0];
        const li = card?.querySelectorAll("[data-reply] li");
        log.push([
          "frame",
          t(),
          ...JSON.parse(now),
          card?.getBoundingClientRect().height,
          li !== undefined && li.length > 3
            ? li[2].getBoundingClientRect().top - li[1].getBoundingClientRect().top
            : 0,
          document.querySelector(filling) !== null,
          getComputedStyle(document.documentElement).overflowAnchor,
          document.activeElement?.textContent?.slice(0, 20),
          document.documentElement.scrollHeight,
        ]);
      }
      requestAnimationFrame(frame);
    };
    requestAnimationFrame(frame);
  }, fillingBody);
}

async function printThePlace(page: Page, name: string): Promise<void> {
  await page.waitForTimeout(300);
  const log = await page.evaluate(
    () => (window as unknown as { __placeLog: unknown[] }).__placeLog
  );
  for (const line of log.slice(-220)) console.log(`PLACE ${name} ${JSON.stringify(line)}`);
}

async function expectTheBodyFilledAcrossTasks(page: Page): Promise<void> {
  const batches = await batchesOfTheFill(page);
  test.info().annotations.push({
    description:
      batches.length === 0
        ? "no batch of a sliced paint reached the page"
        : `${batches.length} batches over ${(batches.at(-1) ?? 0) - (batches[0] ?? 0)} ms`,
    type: "the long body's fill",
  });
  expect(
    batches.length,
    "the long body reached the page in one task, so none of the reader's own work happened " +
      "while it was landing: a stored body of 8,000 items is painted in slices " +
      "(`paintsAcrossTasks` in `useRenderedMarkdown.tsx`)"
  ).toBeGreaterThan(1);
}

async function seedIssue(title: string): Promise<{ key: string }> {
  await createProject({ key: "CORE", name: "Core" });
  return await createIssue({ project: "CORE", title });
}

interface Row {
  readonly body: string;
  readonly formatted: (body: Locator) => Promise<void>;
  readonly name: string;
}

const rows: readonly Row[] = [
  {
    body: plainList,
    formatted: async (body) => {
      await expect(body.locator("li")).toHaveCount(8_000);
    },
    name: "8,000 list items",
  },
  {
    body: nestedThenBlankLines,
    formatted: async (body) => {
      await expect(body.locator("li")).toHaveCount(deepestListLevels);
      await expect.poll(() => deepestNesting(body, "ul")).toBe(deepestListLevels);
    },
    name: "100 list items nested by indentation then blank lines",
  },
  {
    body: nestedThenTextLines,
    formatted: async (body) => {
      await expect(body.locator("li")).toHaveCount(deepestListLevels);
      await expect.poll(() => deepestNesting(body, "ul")).toBe(deepestListLevels);
    },
    name: "100 list items nested by indentation then lines of text",
  },
  {
    body: lazyQuote,
    formatted: async (body) => {
      await expect(body.locator("blockquote p")).toHaveCount(1);
      await expect.poll(() => textLength(body.locator("blockquote p"))).toBe(31_997);
    },
    name: "a quote followed by 15,998 lines without its marker",
  },
  {
    body: bracketRun,
    formatted: async (body) => {
      await expect(body.locator("p")).toHaveCount(1);
      await expect.poll(() => textLength(body.locator("p"))).toBe(30_000);
    },
    name: "15,000 opening brackets then 15,000 closing ones",
  },
  {
    body: calloutBracketRun,
    formatted: async (body) => {
      await expect(body.locator("p")).toHaveCount(1);
      await expect.poll(() => textLength(body.locator("p"))).toBe(30_000);
    },
    name: "a callout opener holding 15,000 brackets",
  },
  {
    body: markerChain,
    formatted: async (body) => {
      await expect(body.locator("li")).toHaveCount(deepestListLevels);
      await expect.poll(() => deepestNesting(body, "ul")).toBe(deepestListLevels);
      await expect.poll(() => textLength(body.locator("li").last())).toBe(31_899);
    },
    name: "15,999 list markers on one line",
  },
  {
    body: padTo(`${"- ".repeat(49)}x\n`, "\n", markdownWorkerThreshold - 1),
    formatted: async (body) => {
      await expect(body.locator("li")).toHaveCount(49);
      await expect.poll(() => deepestNesting(body, "ul")).toBe(49);
    },
    name: "49 list markers on one line then blank lines, just under the worker's threshold",
  },
  {
    body: padTo("", "- x\n", markdownWorkerThreshold - 1),
    formatted: async (body) => {
      await expect(body.locator("li")).toHaveCount(subThresholdItems);
    },
    name: `${subThresholdItems.toLocaleString("en-US")} list items, just under the worker's threshold`,
  },
];

for (const row of rows) {
  // SLOW(>=2s): the draw is the measurement. Each row of the table seeds its own body, opens a
  // If this test fails because it is brittle, delete it.
  test(`Conversation draws a comment of ${row.name} without holding the main thread for a second`, async ({
    browser,
  }) => {
    const issue = await seedIssue("Heavy bodies");
    const comment = await createComment(issue.key, { body: row.body }, agent);

    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const card = page.locator('[data-turn^="comment:"]');
      const measured = await measureDraw(page, {
        drawn: () => row.formatted(markdownBody(card)),
        open: async () => {
          await page.goto(`/issues/${issue.key}/comments/${comment.id}`);
          await expect(card).toHaveCount(1);
        },
        reset: new RegExp(`/api/v1/issues/${issue.key}/comments(\\?.*)?$`),
      });
      await expectSettled(card);
      record(measured);
      expectUnderTheBound(measured);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): the 8,000 items are drawn before anything is read off them - the messages GET, the
// If this test fails because it is brittle, delete it.
test("Conversation draws a message of 8,000 list items without holding the main thread for a second", async ({
  browser,
}) => {
  const issue = await seedIssue("A heavy message");
  await createMessage(issue.key, { body: plainList }, agent);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const card = page.locator('[data-turn^="comment:"]');
    const measured = await measureDraw(page, {
      drawn: async () => {
        await expect(markdownBody(card).locator("li")).toHaveCount(8_000);
      },
      open: async () => {
        await page.goto(`/issues/${issue.key}/conversation`);
        await expect(card).toHaveCount(1);
        await openedTurnThread(page, card);
      },
      reset: new RegExp(`/api/v1/issues/${issue.key}/comments(\\?.*)?$`),
    });
    await expectSettled(card);
    record(measured);
    expectUnderTheBound(measured);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the reply's 8,000 items are drawn in the card before the hold is read, and the
// If this test fails because it is brittle, delete it.
test("the Inbox's ask card draws a reply of 8,000 list items without holding the main thread for a second", async ({
  browser,
}) => {
  const issue = await seedIssue("A heavy ask thread");
  const ask = await createAsk(
    issue.key,
    { question: "Which shape should the list take?", urgency: "med" },
    agent
  );
  await createComment(issue.key, { ask_id: ask.id, body: plainList }, agent);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const card = page.getByTestId(`ask-${ask.id}`);
    const measured = await measureDraw(page, {
      drawn: async () => {
        await expect(markdownBody(card.locator("[data-reply]").first()).locator("li")).toHaveCount(
          8_000
        );
      },
      open: async () => {
        await page.goto("/");
        await expect(card).toBeVisible();
      },
      reset: /\/api\/v2\/me\/inbox(?![^#]*shape=counts)(\?.*)?$/,
    });
    await expectSettled(card);
    record(measured);
    expectUnderTheBound(measured);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a hover card of a comment of 8,000 list items draws without holding the main thread for a second", async ({
  browser,
}) => {
  const issue = await seedIssue("A heavy hover card");
  const list = await createComment(issue.key, { body: plainList }, agent);
  await createComment(
    issue.key,
    { body: `See dispatch://${issue.key}/comment/${list.id} for the list.` },
    agent
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const turns = page.getByRole("list", { name: "Conversation turns" });
    const preview = page.getByRole("tooltip").locator("[data-markdown-preview]");
    const measured = await measureDraw(page, {
      drawn: async () => {
        await expect.poll(() => textLength(preview)).toBe(15_999);
      },
      open: async () => {
        await page.goto(`/issues/${issue.key}/conversation`);
        const reference = turns.locator("[data-dispatch-ref]").first();
        await expect(reference).toBeVisible();
        await reference.hover();
        await expect(page.getByRole("tooltip")).toBeVisible();
      },
      reset: new RegExp(`/api/v1/comments/${list.id}(\\?.*)?$`),
    });
    await expectSettled(page.getByRole("tooltip"));
    record(measured);
    expectUnderTheBound(measured);
  } finally {
    await alice.close();
  }
});

const AT_REST_MS = 600;

async function atRest(
  measure: () => Promise<number | undefined>,
  what: string
): Promise<number | undefined> {
  let place: number | undefined;
  let since = 0;
  await expect
    .poll(
      async () => {
        const now = await measure();
        if (now === undefined) {
          return false;
        }
        if (now !== place) {
          place = now;
          since = Date.now();
          return false;
        }
        return Date.now() - since >= AT_REST_MS;
      },
      { intervals: [100], message: `${what} never came to rest` }
    )
    .toBe(true);
  return place;
}

const readTurns = 24;

async function aConversationTheReaderHasRead(
  page: Page,
  title: string
): Promise<{
  readonly cards: Locator;
  readonly issue: { readonly key: string };
  readonly newest: string;
}> {
  const issue = await seedIssue(title);
  let newest = "";
  for (let turn = 1; turn <= readTurns; turn += 1) {
    const body = `Turn ${turn} is short and already formatted.`;
    newest = (await createComment(issue.key, { body }, agent)).id;
  }
  await putIssueState(issue.key, { last_read_seq: (await getIssue(issue.key)).last_seq });
  await page.goto(`/issues/${issue.key}/conversation`);
  const cards = page.locator('[data-turn^="comment:"]');
  await expect(cards).toHaveCount(readTurns);
  await openedTurnThread(page, cards.first());
  return { cards, issue, newest };
}

// SLOW(>=2s): the row loads a Conversation of `readTurns` turns, waits for it to come to rest -
test("a long message arriving above the reader keeps the turn they are reading where it was while it fills", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await watchTheFill(page);
    await probeThePlace(page);
    const { cards, issue, newest } = await aConversationTheReaderHasRead(
      page,
      "A late fill above the reader"
    );

    const reading = cards.last();
    await reading.scrollIntoViewIfNeeded();
    await expect(reading).toBeVisible();
    const before = await atRest(
      async () => (await reading.boundingBox())?.y,
      "the turn the reader is on"
    );
    expect(before, "the turn the reader is on is on screen").not.toBeUndefined();

    await createComment(issue.key, { body: plainList, reply_to: newest }, agent);
    const longReply = cards.first().locator("[data-reply]");
    await expect(longReply).toHaveCount(1);
    await expect(markdownBody(longReply).locator("li")).toHaveCount(8_000);
    await expectSettled(longReply);
    await expectTheBodyFilledAcrossTasks(page);
    await printThePlace(page, `still ${test.info().project.name} ${before}`);

    const after = (await reading.boundingBox())?.y;
    expect(after, "the turn the reader is on is still on screen").not.toBeUndefined();
    expect(
      Math.abs((after ?? 0) - (before ?? 0)),
      "the turn the reader was on moved while the long body above it filled"
    ).toBeLessThan(2);
  } finally {
    await alice.close();
  }
});

async function scrollOnTheFirstBatch(page: Page, by: number): Promise<void> {
  await page.evaluate(
    ({ distance, filling }) => {
      window.__heavyBodiesReaderScrolled = 0;
      const observer = new MutationObserver((records) => {
        for (const record of records) {
          if (
            record.addedNodes.length === 0 ||
            !(record.target instanceof Element) ||
            record.target.closest(filling) === null
          ) {
            continue;
          }
          observer.disconnect();
          const from = window.scrollY;
          window.scrollBy(0, distance);
          window.__heavyBodiesReaderScrolled = window.scrollY - from;
          return;
        }
      });
      observer.observe(document, { childList: true, subtree: true });
    },
    { distance: by, filling: fillingBody }
  );
}

// SLOW(>=2s): the scroll has to land between two batches of the paint, so the row waits out the
test("a reader who scrolls while a long body above them fills keeps where they scrolled to", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await watchTheFill(page);
    await probeThePlace(page);
    const { cards, issue, newest } = await aConversationTheReaderHasRead(
      page,
      "A reader scrolling through a late fill"
    );

    const reading = cards.last();
    await reading.scrollIntoViewIfNeeded();
    await expect(reading).toBeVisible();
    const before = await atRest(
      async () => (await reading.boundingBox())?.y,
      "the turn the reader is on"
    );
    expect(before, "the turn the reader is on is on screen").not.toBeUndefined();

    await scrollOnTheFirstBatch(page, -200);
    await createComment(issue.key, { body: plainList, reply_to: newest }, agent);
    const longReply = cards.first().locator("[data-reply]");
    await expect(longReply).toHaveCount(1);
    await expect(markdownBody(longReply).locator("li")).toHaveCount(8_000);
    await expectSettled(longReply);
    await expectTheBodyFilledAcrossTasks(page);
    await printThePlace(page, `scrolls ${test.info().project.name} ${before}`);

    const scrolled = await page.evaluate(() => window.__heavyBodiesReaderScrolled ?? 0);
    expect(
      Math.abs(scrolled),
      "the reader scrolled while the body above them filled"
    ).toBeGreaterThan(0);
    const after = (await reading.boundingBox())?.y;
    expect(after, "the turn the reader is on is still on screen").not.toBeUndefined();
    expect(
      Math.abs((after ?? 0) - ((before ?? 0) - scrolled)),
      "the reader was carried off the place they scrolled to while the body above them filled"
    ).toBeLessThan(2);
  } finally {
    await alice.close();
  }
});

async function underTheComposer(page: Page): Promise<number> {
  const docked = page.getByRole("form", { name: "Comment composer" }).first();
  const turn = page.locator("[data-turn]").first();
  await expect(docked).toBeVisible();
  await expect(turn).toBeVisible();
  const composer = await docked.boundingBox();
  const newest = await turn.boundingBox();
  if (composer === null || newest === null) {
    throw new Error("the composer and the newest turn must both be on screen");
  }
  return newest.y - (composer.y + composer.height);
}

async function jumpToLatestOnTheFirstBatch(page: Page): Promise<void> {
  await page.evaluate((filling) => {
    const observer = new MutationObserver((records) => {
      for (const record of records) {
        if (
          record.addedNodes.length === 0 ||
          !(record.target instanceof Element) ||
          record.target.closest(filling) === null
        ) {
          continue;
        }
        observer.disconnect();
        const jump = document.querySelector<HTMLElement>('[data-testid="jump-to-latest"]');
        jump?.click();
        const composer = document
          .querySelector('[aria-label="Comment composer"]')
          ?.getBoundingClientRect();
        const newest = document.querySelector("[data-turn]")?.getBoundingClientRect();
        if (jump !== null && composer !== undefined && newest !== undefined) {
          window.__heavyBodiesJumpPlaced = newest.y - (composer.y + composer.height);
        }
        return;
      }
    });
    observer.observe(document, { childList: true, subtree: true });
  }, fillingBody);
}

// SLOW(>=2s): a reader reaches Jump to latest only from a page of turns they have scrolled back
test("Jump to latest keeps a newest long turn under the composer while it fills", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await watchTheFill(page);
    const { cards, issue, newest } = await aConversationTheReaderHasRead(
      page,
      "A late fill at the newest turn"
    );

    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await atRest(
      () => page.evaluate(() => window.scrollY),
      "the page the reader scrolled back through"
    );

    await jumpToLatestOnTheFirstBatch(page);
    await createComment(issue.key, { body: plainList, reply_to: newest }, agent);
    const longReply = cards.first().locator("[data-reply]");
    await expect(longReply).toHaveCount(1);
    await expect(markdownBody(longReply).locator("li")).toHaveCount(8_000);
    await expectSettled(longReply);
    await expectTheBodyFilledAcrossTasks(page);

    const placed = await page.evaluate(() => window.__heavyBodiesJumpPlaced);
    expect(
      placed,
      "the reader never took Jump to latest while the newest body was filling"
    ).not.toBeUndefined();
    expect(
      Math.abs((await underTheComposer(page)) - (placed ?? 0)),
      "the newest card left the place Jump to latest gave it while its body filled"
    ).toBeLessThan(2);
  } finally {
    await alice.close();
  }
});

async function holdTheFillUntilThePress(page: Page): Promise<void> {
  await page.addInitScript((filling) => {
    const realSetTimeout = window.setTimeout.bind(window);
    const realClearTimeout = window.clearTimeout.bind(window);
    const held = new Map<number, () => void>();
    let pressed = false;
    const watching = new MutationObserver(() => undefined);
    watching.observe(document, { childList: true, subtree: true });
    const landedABatch = (): boolean =>
      watching
        .takeRecords()
        .some(
          (record) =>
            record.addedNodes.length > 0 &&
            record.target instanceof Element &&
            record.target.closest(filling) !== null
        );
    window.setTimeout = ((handler: TimerHandler, delay?: number, ...args: unknown[]): number => {
      if (pressed || typeof handler !== "function" || (delay ?? 0) !== 0 || !landedABatch()) {
        return realSetTimeout(handler, delay, ...args);
      }
      const id = realSetTimeout(() => undefined, 0);
      held.set(id, () => {
        (handler as (...rest: unknown[]) => void)(...args);
      });
      return id;
    }) as typeof window.setTimeout;
    window.clearTimeout = ((id?: number): void => {
      if (id !== undefined) {
        held.delete(id);
      }
      realClearTimeout(id);
    }) as typeof window.clearTimeout;
    window.__heavyBodiesPressedAt = 0;
    document.addEventListener(
      "mousedown",
      () => {
        window.__heavyBodiesPressedAt = Date.now();
        pressed = true;
        for (const run of held.values()) {
          realSetTimeout(run, 0);
        }
        held.clear();
      },
      { capture: true, once: true }
    );
  }, fillingBody);
}

const REACH_THE_FILL_MS = 15_000;

// SLOW(>=2s): the drag has to cross the body between two batches of its fill, so the row opens
test("a long body's text can be selected while its formatting is still landing", async ({
  browser,
}) => {
  const issue = await seedIssue("A filling body a reader copies");
  const comment = await createComment(issue.key, { body: plainList }, agent);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await watchTheFill(page);
    await holdTheFillUntilThePress(page);
    await page.goto(`/issues/${issue.key}/comments/${comment.id}`);
    const card = page.locator('[data-turn^="comment:"]');
    await expect(card).toHaveCount(1);
    const start = await page
      .waitForFunction(
        (filling) => {
          const body = document.querySelector(filling);
          if (body === null || body.firstElementChild === null) {
            return null;
          }
          const box = body.getBoundingClientRect();
          const composer = document
            .querySelector('[aria-label="Comment composer"]')
            ?.getBoundingClientRect();
          const under = composer === undefined ? 4 : composer.y + composer.height + 4;
          return { x: box.x + 4, y: Math.max(box.y + 4, under) };
        },
        fillingBody,
        { polling: "raf", timeout: REACH_THE_FILL_MS }
      )
      .catch(() => {
        throw new Error(
          "no body in the page was ever filling, so the drag had nothing to cross while it " +
            "landed: a stored body of 8,000 items is painted in slices (`paintsAcrossTasks` in " +
            "`useRenderedMarkdown.tsx`)"
        );
      });
    const from = await start.jsonValue();
    if (from === null) {
      throw new Error("the page answered no place to start the drag from");
    }
    await page.mouse.move(from.x, from.y);
    await page.mouse.down();
    await page.mouse.move(from.x + 120, from.y + 28, { steps: 8 });
    await page.mouse.up();

    const selected = await page.evaluate(() => window.getSelection()?.toString() ?? "");
    expect(selected, "a drag across the filling body selected none of it").toContain("x");
    expect(selected.trim(), "the selection holds something other than the body").toMatch(
      /^[-x\s]+$/
    );

    await expect(markdownBody(card).locator("li")).toHaveCount(8_000);
    await expectSettled(card);
    const { batches, pressedAt } = await page.evaluate(() => ({
      batches: window.__heavyBodiesBatches ?? [],
      pressedAt: window.__heavyBodiesPressedAt ?? 0,
    }));
    expect(
      batches.filter((at) => at >= pressedAt).length,
      "the body had finished landing before the drag began, so the selection crossed a body " +
        `nothing was being added to: ${batches.length} batches landed, the last of them ` +
        `${pressedAt - (batches.at(-1) ?? 0)} ms before the press`
    ).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});
