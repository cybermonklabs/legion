/** @stack real the tab draws recent threads on open and keeps all the seed's older cards reachable. */
import type { CommentThreadPage } from "@legion/contracts";

import { getMyState, putIssueState } from "./api";
import { type LargeConversation, seedLargeConversation } from "./conversation-large-seed";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { sqlLiteral } from "./seed";
import { type Browser, devices, expect, type Page, type Response, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

test.use({ trace: "off" });

declare global {
  interface Window {
    __conversationLongTasks?: { duration: number; startTime: number }[];
    __conversationClicks?: { duration: number; startTime: number }[] | null;
    __conversationPressedAt?: number;
    __conversationDraw?: {
      every?: number;
      inBound?: { at: number; ids: string[] };
      last?: string[];
      done?: boolean;
    };
  }
}

const STRESS = process.env.DISPATCH_E2E_CONVERSATION_STRESS === "1";

const ROW_MS = 300_000;

const STRESS_ROW_MS = 900_000;

const DRAW_BOUND_MS = 10_000;

const DRAW_WATCH_MS = 60_000;

const STRESS_DRAW_WATCH_MS = 180_000;

const WATCH_MS = STRESS ? STRESS_DRAW_WATCH_MS : DRAW_WATCH_MS;

const LONG_TASK_MS = 500;

const AFTER_DRAW_MS = 3_000;

const FAILED_READ_MS = 30_000;

const DESKTOP = { viewport: { height: 900, width: 1_440 } };

const { defaultBrowserType: _engine, ...PHONE } = devices["iPhone 13"];

type ContextOptions = Parameters<typeof asUser>[2];

interface CommentPage {
  readonly asked: string | null;
  readonly status: number;
  readonly threads: readonly string[];
  readonly before: string | null | undefined;
  readonly unread?: string;
}

interface PageWatch {
  readonly errors: { readonly at: number; readonly text: string }[];
  pages(): Promise<CommentPage[]>;
}

async function commentPage(response: Response, url: URL): Promise<CommentPage> {
  const asked = url.searchParams.get("before");
  const status = response.status();
  if (status !== 200) return { asked, before: undefined, status, threads: [] };
  try {
    const answer = (await response.json()) as CommentThreadPage;
    return {
      asked,
      before: answer.before,
      status,
      threads: (answer.threads ?? []).map((row) => row.comment.id),
    };
  } catch (error) {
    return { asked, before: undefined, status, threads: [], unread: String(error) };
  }
}

async function watchPage(page: Page, key: string): Promise<PageWatch> {
  await page.addInitScript(() => {
    const tasks: { duration: number; startTime: number }[] = [];
    window.__conversationLongTasks = tasks;
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) {
        tasks.push({ duration: entry.duration, startTime: entry.startTime });
      }
    }).observe({ buffered: true, type: "longtask" });
    if (!PerformanceObserver.supportedEntryTypes.includes("event")) {
      window.__conversationClicks = null;
      return;
    }
    const clicks: { duration: number; startTime: number }[] = [];
    window.__conversationClicks = clicks;
    const clickEntries: PerformanceObserverInit & { durationThreshold: number } = {
      buffered: true,
      durationThreshold: 16,
      type: "event",
    };
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) {
        if (entry.name === "click") {
          clicks.push({ duration: entry.duration, startTime: entry.startTime });
        }
      }
    }).observe(clickEntries);
  });
  const errors: { at: number; text: string }[] = [];
  page.on("pageerror", (error) => {
    errors.push({ at: Date.now(), text: `${error.name}: ${error.message}` });
  });
  page.on("console", (message) => {
    if (message.type() === "error") errors.push({ at: Date.now(), text: message.text() });
  });
  page.on("crash", () => {
    errors.push({ at: Date.now(), text: "the page crashed" });
  });
  const path = `/api/v1/issues/${encodeURIComponent(key)}/comments`;
  const read: Promise<CommentPage>[] = [];
  page.on("response", (response) => {
    const url = new URL(response.url());
    if (
      response.request().method() === "GET" &&
      url.pathname === path &&
      url.searchParams.get("order") === "conversation"
    ) {
      read.push(commentPage(response, url));
    }
  });
  return { errors, pages: () => Promise.all(read) };
}

async function openIssue(page: Page, seed: LargeConversation): Promise<void> {
  const requests = watchApiRequests(page);
  await page.goto(`/issues/${seed.key}`);
  await expect(page.getByRole("heading", { level: 1, name: seed.title })).toBeVisible();
  await expectQueriesSettled(page, requests, () =>
    expect(page.getByRole("tab", { name: "Conversation" })).toBeVisible()
  );
}

async function pressConversation(page: Page, expected: readonly string[] = []): Promise<number> {
  const tab = page.getByRole("tab", { name: "Conversation" });
  await tab.evaluate(
    (element: HTMLElement, { bound, expected, watch }) => {
      element.addEventListener(
        "click",
        (event) => {
          const at = event.timeStamp;
          window.__conversationPressedAt = at;
          if (expected.length === 0) return;
          const want = new Set(expected);
          const record: NonNullable<Window["__conversationDraw"]> = {};
          window.__conversationDraw = record;
          const list = () => document.querySelector('ol[aria-label="Conversation turns"]');
          const turns = () =>
            Array.from(list()?.querySelectorAll<HTMLElement>(":scope > li") ?? [], (card) =>
              card.textContent?.trim() ? (card.dataset.turn ?? "") : ""
            );
          const observer = new MutationObserver(() => {
            if (list()?.childElementCount !== want.size) return;
            const ids = turns();
            if (ids.length !== want.size || new Set(ids).size !== want.size) return;
            if (!ids.every((id) => want.has(id))) return;
            const every = performance.now() - at;
            record.every = every;
            record.inBound ??= { at: every, ids };
            record.last = ids;
            observer.disconnect();
          });
          observer.observe(document, { childList: true, subtree: true });
          setTimeout(() => {
            record.inBound ??= { at: performance.now() - at, ids: turns() };
          }, bound);
          setTimeout(() => {
            observer.disconnect();
            record.last ??= turns();
            record.done = true;
          }, watch);
        },
        { capture: true, once: true }
      );
    },
    { bound: DRAW_BOUND_MS, expected, watch: WATCH_MS }
  );
  await tab.click();
  const pressedAt = await page.evaluate(() => window.__conversationPressedAt);
  if (pressedAt === undefined) throw new Error("the Conversation tab heard no click");
  return pressedAt;
}

function drawnTurns(page: Page): Promise<{ at: number; ids: string[] }> {
  return page.evaluate(() => ({
    at: performance.now(),
    ids: Array.from(
      document.querySelectorAll<HTMLElement>('ol[aria-label="Conversation turns"] > li'),
      (card) => (card.textContent?.trim() ? (card.dataset.turn ?? "") : "")
    ),
  }));
}

async function loadAllOlder(page: Page, maximum: number): Promise<void> {
  const older = page.getByRole("button", { name: "Load older conversations" });
  const answers: Response[] = [];
  const record = (response: Response) => {
    const url = new URL(response.url());
    if (
      response.request().method() === "GET" &&
      /\/api\/v1\/issues\/[^/]+\/(?:comments|asks)$/u.test(url.pathname) &&
      url.searchParams.get("order") === "conversation" &&
      url.searchParams.has("before")
    ) {
      answers.push(response);
    }
  };
  page.on("response", record);
  try {
    await expect(older, "the first page offers Load older conversations").toBeVisible({
      timeout: 15_000,
    });
    const presses = await page.evaluate(
      ({ maximum, stall }) => {
        const pressed = Promise.withResolvers<number>();
        let count = 0;
        let awaitingBusy = false;
        let progressed = performance.now();
        const find = () =>
          Array.from(document.querySelectorAll("button")).find(
            (button) => button.textContent?.trim() === "Load older conversations"
          );
        const finish = (outcome: () => void) => {
          observer.disconnect();
          clearInterval(watchdog);
          outcome();
        };
        const step = () => {
          const button = find();
          if (button === undefined) {
            finish(() => pressed.resolve(count));
            return;
          }
          if (button.getAttribute("aria-busy") === "true") {
            awaitingBusy = false;
            return;
          }
          if (awaitingBusy) return;
          if (count >= maximum) {
            finish(() =>
              pressed.reject(
                new Error(`Load older conversations is still offered after ${count} presses`)
              )
            );
            return;
          }
          count += 1;
          awaitingBusy = true;
          progressed = performance.now();
          button.click();
        };
        const observer = new MutationObserver(step);
        observer.observe(document.body, {
          attributeFilter: ["aria-busy"],
          attributes: true,
          childList: true,
          subtree: true,
        });
        const watchdog = setInterval(() => {
          if (performance.now() - progressed > stall) {
            finish(() =>
              pressed.reject(
                new Error(`older page ${count} did not answer within ${stall} ms of its press`)
              )
            );
          }
        }, 1_000);
        step();
        return pressed.promise;
      },
      { maximum, stall: 15_000 }
    );
    await expect
      .poll(() => answers.length, {
        message: `the ${presses} presses of Load older conversations each have their answer`,
        timeout: 15_000,
      })
      .toBeGreaterThanOrEqual(presses);
    expect(
      answers
        .filter((answer) => !answer.ok())
        .map((answer) => `${answer.status()} ${answer.url()}`),
      "older pages the server refused"
    ).toEqual([]);
    await expect(older).toHaveCount(0);
  } finally {
    page.off("response", record);
  }
}

function differ(ids: readonly string[], expected: ReadonlySet<string>) {
  const drawn = new Set(ids);
  return {
    extra: ids.filter((id) => !expected.has(id)).length + (ids.length - drawn.size),
    missing: [...expected].filter((id) => !drawn.has(id)).length,
  };
}

const CARD_KINDS = ["comment", "ask", "message", "handoff"] as const;
type CardKind = (typeof CARD_KINDS)[number];

function cardsOf(seed: LargeConversation, kinds: readonly CardKind[]): Set<string> {
  const ids = {
    ask: seed.asks,
    comment: seed.roots,
    handoff: seed.handoffs,
    message: seed.messages,
  };
  return new Set(kinds.flatMap((kind) => ids[kind].map((id) => `${kind}:${id}`)));
}

function byKind(ids: readonly string[]): string {
  return CARD_KINDS.map(
    (kind) => `${ids.filter((id) => id.startsWith(`${kind}:`)).length} ${kind}`
  ).join(", ");
}

interface Drawn {
  readonly every: number | undefined;
  readonly inBound: { readonly at: number; readonly ids: readonly string[] };
  readonly last: readonly string[];
}

async function drawnInPage(page: Page): Promise<Drawn> {
  const finished = await page.waitForFunction(
    () => {
      const record = window.__conversationDraw;
      return record !== undefined && (record.every !== undefined || record.done === true)
        ? record
        : false;
    },
    undefined,
    { polling: 1_000, timeout: WATCH_MS + 5_000 }
  );
  const record = (await finished.jsonValue()) as NonNullable<Window["__conversationDraw"]>;
  return {
    every: record.every,
    inBound: record.inBound ?? { at: 0, ids: [] },
    last: record.last ?? [],
  };
}

async function longTasksFrom(
  page: Page,
  pressedAt: number
): Promise<{ duration: number; startTime: number }[]> {
  const tasks = await page.evaluate(async (settle) => {
    const settled = Promise.withResolvers<void>();
    setTimeout(settled.resolve, settle);
    await settled.promise;
    return window.__conversationLongTasks ?? null;
  }, AFTER_DRAW_MS);
  if (tasks === null) throw new Error("the page's long-task observer never started");
  return tasks.filter((task) => task.startTime + task.duration > pressedAt);
}

async function pressTiming(page: Page, pressedAt: number): Promise<number> {
  const clicks = await page.evaluate(() => window.__conversationClicks);
  if (clicks === undefined) throw new Error("the page's Event Timing observer never started");
  if (clicks === null) throw new Error("this browser reports no Event Timing for the click");
  const click = clicks.find(({ startTime }) => Math.abs(startTime - pressedAt) < 1);
  if (click === undefined) {
    throw new Error(
      `no Event Timing entry starts at the press (${clicks.length} click entries): the instrument did not see it`
    );
  }
  return click.duration;
}

async function drawsEveryCardInBounds(
  browser: Browser,
  seed: LargeConversation,
  options: ContextOptions
): Promise<void> {
  const expected = cardsOf(seed, CARD_KINDS);
  const context = await asUser(browser, "alice", options);
  try {
    const page = await context.newPage();
    const watch = await watchPage(page, seed.key);
    await openIssue(page, seed);
    const pressedWall = Date.now();
    const pressedAt = await pressConversation(page, [...expected]);
    await expect(
      page.getByRole("list", { name: "Conversation turns" }).locator(":scope > li").first()
    ).toBeVisible({ timeout: DRAW_BOUND_MS });
    try {
      await loadAllOlder(
        page,
        Math.ceil(seed.roots.length / 25) + Math.ceil(seed.asks.length / 25)
      );
    } catch (error) {
      const drawn = await drawnTurns(page);
      const tasks = await longTasksFrom(page, pressedAt);
      console.log(
        `LARGE paging stopped at ${drawn.ids.length}/${expected.size} turns; ` +
          `longest task was ${Math.max(0, ...tasks.map(({ duration }) => duration))} ms`
      );
      throw error;
    }
    const drawn = await drawnInPage(page);
    if (STRESS) {
      const targetId = drawn.last[2999];
      if (!targetId?.startsWith("comment:"))
        throw new Error(`turn 3000 is not a comment: ${targetId}`);
      const phrase = (
        await sql(
          `select split_part(body, ':', 1) from comments where id = ${sqlLiteral(targetId.slice(8))}::uuid`
        )
      ).trim();
      expect(phrase).toMatch(/^Note \d+ on /u);
      const target = page.locator(`[data-turn="${targetId}"]`);
      await expect(target).toHaveAttribute("data-turn-deferred", "");
      const found = await page.evaluate((text) => {
        const browserFind: unknown = Reflect.get(window, "find");
        if (typeof browserFind !== "function")
          throw new Error("Chromium did not expose native Find");
        return browserFind.call(window, text) === true;
      }, phrase);
      expect(found, `native Find should find loaded turn 3000 before scrolling`).toBe(true);
      await expect(target).not.toHaveAttribute("data-turn-deferred", "");
      await expect(target).toContainText(phrase);
      await expect(target).toBeInViewport();
      await expect
        .poll(
          () =>
            target.evaluate((turn, text) => {
              const allText = document.createTreeWalker(turn, NodeFilter.SHOW_TEXT);
              for (let node = allText.nextNode(); node !== null; node = allText.nextNode()) {
                const start = node.textContent?.indexOf(text) ?? -1;
                if (start < 0) continue;
                const range = document.createRange();
                range.setStart(node, start);
                range.setEnd(node, start + text.length);
                return [...range.getClientRects()].some(
                  (rect) => rect.bottom > 0 && rect.top < window.innerHeight
                );
              }
              return false;
            }, phrase),
          { message: "the found phrase stays in view after the card mounts" }
        )
        .toBe(true);
    }
    const last = page
      .getByRole("list", { name: "Conversation turns" })
      .locator(":scope > li")
      .last();
    await last.scrollIntoViewIfNeeded();
    await expect(last).not.toHaveAttribute("data-turn-deferred", "");
    await expect(last).not.toBeEmpty();
    const tasks = await longTasksFrom(page, pressedAt);
    const pressed = await pressTiming(page, pressedAt);
    const pages = await watch.pages();

    const { extra, missing } = differ(drawn.last, expected);
    const inBound = differ(drawn.inBound.ids, expected);
    const longest = tasks.reduce((most, task) => (task.duration > most.duration ? task : most), {
      duration: 0,
      startTime: pressedAt,
    });
    const over = tasks.filter((task) => task.duration > LONG_TASK_MS);
    const held = Math.round(tasks.reduce((sum, task) => sum + task.duration, 0));
    const roots = new Set(seed.roots);
    const walked = new Set(pages.flatMap((read) => read.threads));
    const statuses = [...new Set(pages.map((read) => read.status))].join(", ");
    const pageFaults = {
      endedOnNull: pages.some((read) => read.status === 200 && read.before === null),
      extra: [...walked].filter((id) => !roots.has(id)).length,
      missing: seed.roots.filter((id) => !walked.has(id)).length,
      notFollowed: pages.filter(
        (read) =>
          typeof read.before === "string" && !pages.some((next) => next.asked === read.before)
      ).length,
      unread: pages.filter((read) => read.unread !== undefined).length,
    };
    const everyAt =
      drawn.every === undefined
        ? `no read within ${WATCH_MS / 1000} s held every one`
        : `a read held every one ${Math.round(drawn.every)} ms after the press`;
    const readings = [
      {
        description: `${drawn.inBound.ids.length} of ${expected.size} cards at ${Math.round(drawn.inBound.at)} ms after the press; ${everyAt}`,
        type: "cards drawn",
      },
      {
        description: `${tasks.length} long tasks, ${over.length} over ${LONG_TASK_MS} ms, ${held} ms in all; the longest ${Math.round(longest.duration)} ms`,
        type: "long tasks from the press on",
      },
      {
        description: `${Math.round(pressed)} ms from the click to its next paint`,
        type: "the press",
      },
      {
        description: `${pages.length} pages, ${walked.size} threads`,
        type: "pages of the paged comments route",
      },
      { description: `${watch.errors.length}`, type: "errors the page recorded" },
    ];
    test.info().annotations.push(...readings);
    console.log(
      readings.map(({ description, type }) => `LARGE ${type}: ${description}`).join("\n")
    );

    if (!STRESS) {
      expect
        .soft(
          drawn.every ?? Number.POSITIVE_INFINITY,
          `the tab drew ${drawn.inBound.ids.length} of the seed's ${expected.size} cards (${byKind(drawn.inBound.ids)} of ${byKind([...expected])}) by its last read within ${DRAW_BOUND_MS} ms of the press, at ${Math.round(drawn.inBound.at)} ms: ${inBound.missing} missing and ${inBound.extra} not the seed's; ${everyAt}`
        )
        .toBeLessThanOrEqual(DRAW_BOUND_MS);
    }
    expect.soft({ extra, missing }, "paging reaches every card exactly once").toEqual({
      extra: 0,
      missing: 0,
    });
    expect
      .soft(
        pageFaults,
        `the page read ${pages.length} pages of GET /api/v1/issues/${seed.key}/comments?order=conversation (status ${statuses || "none"}), holding ${walked.size} threads where the seed wrote ${roots.size}`
      )
      .toEqual({ endedOnNull: true, extra: 0, missing: 0, notFollowed: 0, unread: 0 });
    expect
      .soft(
        longest.duration,
        `from the press on the page ran ${tasks.length} long tasks, ${over.length} of them over ${LONG_TASK_MS} ms, ${held} ms in all; the longest ran ${Math.round(longest.duration)} ms from ${Math.round(longest.startTime - pressedAt)} ms after the press`
      )
      .toBeLessThanOrEqual(LONG_TASK_MS);
    expect
      .soft(pressed, `the click on Conversation ran ${Math.round(pressed)} ms to its next paint`)
      .toBeLessThanOrEqual(LONG_TASK_MS);
    expect
      .soft(
        watch.errors.map(({ at, text }) => `${at - pressedWall} ms from the press: ${text}`),
        `the page recorded ${watch.errors.length} errors`
      )
      .toEqual([]);
    await expect
      .soft(page.getByRole("list", { name: "Conversation turns" }).locator(":scope > li"))
      .toHaveCount(drawn.last.length);
  } finally {
    await context.close();
  }
}

interface ReaderMarks {
  readonly issue: number;
  readonly threads: string;
}

async function readerMarks(key: string): Promise<ReaderMarks> {
  const [state, threads] = await Promise.all([
    getMyState("alice"),
    sql(
      `select coalesce(jsonb_agg(jsonb_build_object('thread_id', thread_id, 'read_through', read_through)), '[]') from user_threads where login = 'alice' and issue_key = ${sqlLiteral(key)}`
    ),
  ]);
  return { issue: state[key]?.last_read_seq ?? 0, threads };
}

async function restoreReaderMarks(key: string, marks: ReaderMarks): Promise<void> {
  await Promise.all([
    putIssueState(key, { last_read_seq: marks.issue }),
    sql(
      `update user_threads set read_through = saved.read_through from jsonb_to_recordset(${sqlLiteral(marks.threads)}::jsonb) as saved(thread_id uuid, read_through timestamptz) where user_threads.login = 'alice' and user_threads.thread_id = saved.thread_id`
    ),
  ]);
}

test.describe(() => {
  test.describe.configure({ mode: "serial" });
  test.use({
    // biome-ignore lint/correctness/noEmptyPattern: the override takes no fixture.
    freshDatabase: async ({}, use) => {
      await use(undefined);
    },
  });

  let seed: LargeConversation;
  let marks: ReaderMarks;

  test.beforeAll(async () => {
    test.setTimeout(STRESS ? STRESS_ROW_MS : ROW_MS);
    await resetDatabase();
    seed = await seedLargeConversation(STRESS ? 3 : 1);
    marks = await readerMarks(seed.key);
  });

  test.beforeEach(async () => {
    await restoreReaderMarks(seed.key, marks);
  });

  if (STRESS) {
    // SLOW(>=2s): seeds 3,840 turns, then pages the largest issue's Conversation through every card
    test("at 1440 px with 3,840 turns the click on Conversation paints within 500 ms, no long task runs over 500 ms, paging reaches every card exactly once, and Find reaches turn 3,000", async ({
      browser,
    }) => {
      test.setTimeout(STRESS_ROW_MS);
      await drawsEveryCardInBounds(browser, seed, DESKTOP);
    });
    return;
  }

  // SLOW(>=2s): reads the draw of every card of the largest issue's Conversation from the press
  // If this test fails because it is brittle, delete it.
  test("at 1440 px the Conversation of the largest issue draws every card within 10 s of the press, with no long task over 500 ms and no error", async ({
    browser,
  }) => {
    test.setTimeout(ROW_MS);
    await drawsEveryCardInBounds(browser, seed, DESKTOP);
  });

  // SLOW(>=2s): reads the draw of every card of the largest issue's Conversation from the press
  // If this test fails because it is brittle, delete it.
  test("at 390 px the Conversation of the largest issue draws every card within 10 s of the press, with no long task over 500 ms and no error", async ({
    browser,
  }) => {
    test.setTimeout(ROW_MS);
    await drawsEveryCardInBounds(browser, seed, PHONE);
  });

  // SLOW(>=2s): opens the largest issue, then waits out the page's retries of the failed comments
  test("when the largest issue's comments read fails, its Conversation says so and draws the asks, messages and handoffs the other reads returned", async ({
    browser,
  }) => {
    test.setTimeout(ROW_MS);
    const expected = cardsOf(seed, ["ask", "message", "handoff"]);
    const context = await asUser(browser, "alice", DESKTOP);
    try {
      const page = await context.newPage();
      const path = `/api/v1/issues/${encodeURIComponent(seed.key)}/comments`;
      await page.route(
        (url) => url.pathname === path,
        (route) =>
          route.request().method() === "GET"
            ? route.fulfill({
                body: JSON.stringify({ code: "SERVER_ERROR", error: "boom" }),
                contentType: "application/json",
                status: 500,
              })
            : route.fallback()
      );
      await openIssue(page, seed);
      await pressConversation(page);
      const deadline = Date.now() + FAILED_READ_MS;
      const left = () => Math.max(1, deadline - Date.now());
      const panel = page.getByRole("tabpanel", { name: "Conversation" });
      await expect(panel.getByText("Could not load the comments.")).toBeVisible({
        timeout: left(),
      });
      await loadAllOlder(page, Math.ceil(seed.asks.length / 25));
      await Promise.all([
        expect
          .soft(
            panel.getByText("Could not load the comments."),
            "the Conversation says its comments read failed"
          )
          .toBeVisible({ timeout: left() }),
        expect.soft
          .poll(
            async () => {
              const drawn = await drawnTurns(page);
              return { drawn: byKind(drawn.ids), ...differ(drawn.ids, expected) };
            },
            {
              message: `within ${FAILED_READ_MS} ms of the press, the Conversation draws the seed's ${byKind([...expected])} cards and no other`,
              timeout: left(),
            }
          )
          .toEqual({ drawn: byKind([...expected]), extra: 0, missing: 0 }),
      ]);
      expect(
        Date.now(),
        `the Conversation drew the cards the other reads returned within ${FAILED_READ_MS} ms of the press`
      ).toBeLessThanOrEqual(deadline);
      const said = (await panel.getByText(/^Could not load/).allTextContents()).join(" | ");
      test.info().annotations.push({ description: said, type: "what the Conversation said" });
      console.log(`LARGE what the Conversation said: ${said}`);
    } finally {
      await context.close();
    }
  });
});
