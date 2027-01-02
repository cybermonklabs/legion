import type { AskThreadPage, CommentThreadPage, MessageThreadPage } from "@legion/contracts";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { type LargeConversation, seedLargeConversation } from "./conversation-large-seed";
import { nextFrames } from "./frames";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { sqlLiteral } from "./seed";
import { type Browser, devices, expect, type Page, type Response, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

test.use({ trace: "off" });

declare global {
  interface Window {
    __threadsLongTasks?: { duration: number; startTime: number }[];
    __threadsFirstRows?: number;
    __threadsHeldFrames?: number;
    __threadsMovedFrames?: number;
  }
}

const ROW_MS = 300_000;

const FIRST_SCREEN_MS = 10_000;

const OPEN_MS = 10_000;

const LONG_TASK_MS = 500;

const PRESS_BYTES = 625 * 1024;

const AFTER_DRAW_MS = 3_000;

const FULL_ROWS = 200;

const DESKTOP = { viewport: { height: 900, width: 1_440 } };

const { defaultBrowserType: _engine, ...PHONE } = devices["iPhone 13"];

type ContextOptions = Parameters<typeof asUser>[2];

const LIST_READS = ["comments", "messages", "asks"] as const;

type ListRead = (typeof LIST_READS)[number];

interface ListPage {
  readonly read: ListRead;
  readonly asked: string | null;
  readonly next: string | null | undefined;
  readonly ids: readonly string[];
  readonly status: number;
  readonly url: string;
}

interface Watch {
  readonly errors: string[];
  bytesFrom(index: number): Promise<number>;
  pages(): Promise<ListPage[]>;
  responses(): number;
}

async function pageOf(read: ListRead, response: Response) {
  if (read === "comments") {
    const answer: CommentThreadPage = await response.json();
    return { ids: (answer.threads ?? []).map((row) => row.comment.id), next: answer.before };
  }
  if (read === "messages") {
    const answer: MessageThreadPage = await response.json();
    return { ids: (answer.threads ?? []).map((row) => row.message.id), next: answer.before };
  }
  const answer: AskThreadPage = await response.json();
  return { ids: (answer.threads ?? []).map((ask) => ask.id), next: answer.before };
}

async function watchPage(page: Page, key: string): Promise<Watch> {
  await page.addInitScript(() => {
    const tasks: { duration: number; startTime: number }[] = [];
    window.__threadsLongTasks = tasks;
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) {
        tasks.push({ duration: entry.duration, startTime: entry.startTime });
      }
    }).observe({ buffered: true, type: "longtask" });
  });
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
  page.on("console", (message) => {
    if (message.type() === "error") errors.push(message.text());
  });
  page.on("crash", () => errors.push("the page crashed"));
  const sizes: Promise<number>[] = [];
  page.on("requestfinished", (request) => {
    if (!new URL(request.url()).pathname.startsWith("/api/")) return;
    sizes.push(request.sizes().then((size) => size.responseBodySize));
  });
  const pages: Promise<ListPage>[] = [];
  page.on("response", (response) => {
    const url = new URL(response.url());
    const read = LIST_READS.find(
      (name) => url.pathname === `/api/v1/issues/${encodeURIComponent(key)}/${name}`
    );
    if (
      read === undefined ||
      response.request().method() !== "GET" ||
      !url.searchParams.has("limit") ||
      url.searchParams.has("artifact")
    ) {
      return;
    }
    const asked = url.searchParams.get("before");
    const status = response.status();
    pages.push(
      status !== 200
        ? Promise.resolve({ asked, ids: [], next: undefined, read, status, url: url.search })
        : pageOf(read, response).then((answer) => ({
            asked,
            ...answer,
            read,
            status,
            url: url.search,
          }))
    );
  });
  return {
    bytesFrom: async (index) =>
      (await Promise.all(sizes.slice(index))).reduce((sum, size) => sum + size, 0),
    errors,
    pages: () => Promise.all(pages),
    responses: () => sizes.length,
  };
}

function threadsTab(page: Page) {
  return page.getByRole("tablist", { name: "Issue detail" }).getByRole("tab", { name: "Threads" });
}

function list(page: Page) {
  return page.getByRole("list", { name: "Threads" });
}

function pressThreads(page: Page): Promise<number> {
  return threadsTab(page).evaluate((tab: HTMLElement) => {
    const pressed = Promise.withResolvers<number>();
    setTimeout(() => {
      const at = performance.now();
      const observer = new MutationObserver(() => {
        if (document.querySelector('ul[aria-label="Threads"] [data-inbox-row]') === null) return;
        window.__threadsFirstRows = performance.now() - at;
        observer.disconnect();
      });
      observer.observe(document, { childList: true, subtree: true });
      pressed.resolve(at);
      tab.click();
    });
    return pressed.promise;
  });
}

function drawnRows(page: Page): Promise<string[]> {
  return list(page)
    .locator("[data-inbox-row]")
    .evaluateAll((rows) =>
      rows.map((row) => (row.getAttribute("data-inbox-row") ?? "").replace(/^reply:/u, ""))
    );
}

const heldPages = new Set<() => void>();

async function holdOlderPages(page: Page): Promise<void> {
  await page.route(
    (url) =>
      /^\/api\/v1\/issues\/[^/]+\/(?:comments|messages|asks)$/u.test(url.pathname) &&
      url.searchParams.has("before"),
    async (route) => {
      const held = Promise.withResolvers<void>();
      heldPages.add(held.resolve);
      const timer = setTimeout(held.resolve, 700);
      await held.promise;
      clearTimeout(timer);
      heldPages.delete(held.resolve);
      await route.continue().catch(() => undefined);
    }
  );
}

async function olderPagesAnswer(page: Page, drawn: number): Promise<void> {
  const rows = list(page).locator("[data-inbox-row]");
  const place = () =>
    rows.nth(drawn - 1).evaluate((row) => ({
      id: row.getAttribute("data-inbox-row"),
      top: row.getBoundingClientRect().top,
    }));
  const was = await place();
  const out = heldPages.size;
  for (const release of heldPages) release();
  await expect(
    list(page).locator('[data-issue-threads-more][aria-busy="true"]'),
    "CONTROL the press has ended"
  ).toHaveCount(0);
  const is = await place();
  const now = await rows.count();
  const last = await rows.last().evaluate((row) => row.getBoundingClientRect().top);
  if (out > 0) {
    console.log(
      `CONTROL ${out} reads out at ${drawn} rows, ${now - drawn} came late: the same row moved ${Math.round(is.top - was.top)} px (${is.id === was.id}), the last row stands ${Math.round(last - is.top)} px lower`
    );
  }
}

async function hasMoreToShow(page: Page): Promise<boolean> {
  const button = list(page).locator("[data-issue-threads-more]");
  await expect(button.filter({ hasText: /^Loading/u })).toHaveCount(0);
  return (await button.count()) > 0;
}

async function watchHeldFrames(page: Page): Promise<void> {
  await list(page).evaluate((ul) => {
    window.__threadsHeldFrames = 0;
    window.__threadsMovedFrames = 0;
    const box = ul.closest("[data-issue-threads-scroller]");
    let top = box?.scrollTop ?? 0;
    let last: { readonly row: Element; readonly top: number } | undefined;
    const frame = () => {
      const scroller = box?.getBoundingClientRect();
      if (scroller !== undefined) {
        const rows = ul.children;
        let low = 0;
        let high = rows.length;
        while (low < high) {
          const middle = (low + high) >> 1;
          if ((rows[middle]?.getBoundingClientRect().bottom ?? 0) <= scroller.top) low = middle + 1;
          else high = middle;
        }
        const first = rows[low];
        const still = Math.abs((box?.scrollTop ?? 0) - top) < 0.5;
        top = box?.scrollTop ?? 0;
        if (still && last?.row.isConnected) {
          if (Math.abs(last.row.getBoundingClientRect().top - last.top) > 1) {
            window.__threadsMovedFrames = (window.__threadsMovedFrames ?? 0) + 1;
          }
        }
        last =
          first === undefined ? undefined : { row: first, top: first.getBoundingClientRect().top };
        for (let index = low; index < rows.length; index += 1) {
          const row = rows[index];
          if (row === undefined || row.getBoundingClientRect().top >= scroller.bottom) break;
          if (row.hasAttribute("data-inbox-row-held")) {
            window.__threadsHeldFrames = (window.__threadsHeldFrames ?? 0) + 1;
            break;
          }
        }
      }
      if (ul.isConnected) requestAnimationFrame(frame);
    };
    requestAnimationFrame(frame);
  });
}

function fromEnds(page: Page): Promise<{ readonly end: number; readonly top: number }> {
  return list(page).evaluate((ul) => {
    const box = ul.closest("[data-issue-threads-scroller]");
    if (box === null) return { end: -1, top: -1 };
    return {
      end: Math.round(box.scrollHeight - box.clientHeight - box.scrollTop),
      top: Math.round(box.scrollTop),
    };
  });
}

function oldestTop(page: Page): Promise<number> {
  return list(page)
    .locator("[data-inbox-row]")
    .last()
    .evaluate((row) => row.getBoundingClientRect().top);
}

async function longTasks(page: Page, from: number) {
  const tasks = await page.evaluate(async (settle) => {
    const settled = Promise.withResolvers<void>();
    setTimeout(settled.resolve, settle);
    await settled.promise;
    return window.__threadsLongTasks ?? null;
  }, AFTER_DRAW_MS);
  if (tasks === null) throw new Error("the page's long-task observer never started");
  return tasks.filter((task) => task.startTime >= from);
}

async function largestThread(key: string): Promise<{ id: string; replies: number }> {
  const answer = await sql(
    `select r.id || ' ' || count(c.id)
       from comments r join comments c on c.reply_to = r.id
      where r.issue_key = ${sqlLiteral(key)} and r.reply_to is null and r.ask_id is null
      group by r.id
      order by count(c.id) desc, r.created_at desc
      limit 1`
  );
  const [id = "", replies = "0"] = answer.trim().split(/\s+/u);
  return { id, replies: Number(replies) };
}

async function threadsHoldTheLargestIssue(
  browser: Browser,
  seed: LargeConversation,
  options: ContextOptions
): Promise<void> {
  const context = await asUser(browser, "alice", options);
  try {
    const page = await context.newPage();
    const watch = await watchPage(page, seed.key);
    await holdOlderPages(page);
    const requests = watchApiRequests(page);
    await page.goto(`${buildIssuePath({ key: seed.key, kind: "issue" })}?threads=1`);
    await expect(page.getByRole("heading", { level: 1, name: seed.title })).toBeVisible();
    await expectQueriesSettled(page, requests, () => expect(threadsTab(page)).toBeVisible());
    const pressIndex = watch.responses();
    const pagesBefore = (await watch.pages()).length;
    const pressedAt = await pressThreads(page);
    await expectQueriesSettled(page, requests, () =>
      expect(list(page).locator("[data-inbox-row]").first()).toBeVisible({
        timeout: FIRST_SCREEN_MS,
      })
    );
    const firstRows = await page.evaluate(() => window.__threadsFirstRows ?? null);
    const pressBytes = await watch.bytesFrom(pressIndex);
    const pressPages = (await watch.pages()).slice(pagesBefore);

    const more = list(page).getByRole("button", { name: /^Show more/u });
    const moved: number[] = [];
    await watchHeldFrames(page);
    const clicks: number[] = [];
    while (await hasMoreToShow(page)) {
      const drawn = await list(page).locator("[data-inbox-row]").count();
      await olderPagesAnswer(page, drawn);
      await more.scrollIntoViewIfNeeded();
      await nextFrames(page);
      const before = await oldestTop(page);
      const oldest = list(page)
        .locator("[data-inbox-row]")
        .nth(drawn - 1);
      clicks.push(Math.round((await page.evaluate(() => performance.now())) - pressedAt));
      await more.click();
      await expect
        .poll(() => list(page).locator("[data-inbox-row]").count(), { timeout: 30_000 })
        .toBeGreaterThan(drawn);
      moved.push(
        Math.abs((await oldest.evaluate((row) => row.getBoundingClientRect().top)) - before)
      );
    }
    await list(page).focus();
    await page.keyboard.press("End");
    await expect.poll(async () => (await fromEnds(page)).end).toBe(0);
    await page.keyboard.press("Home");
    const home = (await fromEnds(page)).top;
    await page.keyboard.press("End");
    await expect.poll(async () => (await fromEnds(page)).end).toBe(0);
    const end = (await fromEnds(page)).end;
    const full = await list(page).locator("[data-inbox-row]:not([data-inbox-row-held])").count();
    const heldFrames = await page.evaluate(() => window.__threadsHeldFrames ?? -1);
    const movedFrames = await page.evaluate(() => window.__threadsMovedFrames ?? -1);
    const pages = await watch.pages();
    const drawn = await drawnRows(page);
    const returned = new Set(pages.flatMap((read) => read.ids));

    const largest = await largestThread(seed.key);
    const row = list(page).locator(`[data-inbox-row="reply:${largest.id}"]`);
    await row.scrollIntoViewIfNeeded();
    const openedAt = Date.now();
    await row.locator("time").first().click();
    const pane = page.locator("#issue-threads-panel [data-testid='inbox-pane']");
    const conversation = pane.locator("[data-foot-conversation]");
    await expect(conversation, "the largest thread's replies stand open or folded").toHaveAttribute(
      "data-foot-conversation",
      /^(?:open|line)$/u,
      { timeout: OPEN_MS }
    );
    const form = await conversation.getAttribute("data-foot-conversation");
    if (form === "line") await pane.locator("[data-foot-line]").click();
    await expect
      .poll(() => pane.locator("[data-inbox-thread-turn]").count(), {
        timeout: Math.max(1, OPEN_MS - (Date.now() - openedAt)),
      })
      .toBeGreaterThanOrEqual(largest.replies);
    const opened = Date.now() - openedAt;
    expect
      .soft(
        opened,
        `the largest thread's replies drawn ${opened} ms after the press on its row, ${form === "line" ? "folded, then opened by their line" : "open"}`
      )
      .toBeLessThanOrEqual(OPEN_MS);
    const tasks = await longTasks(page, pressedAt);

    const longest = tasks.reduce((most, task) => Math.max(most, task.duration), 0);
    const firstPages = Object.fromEntries(
      LIST_READS.map((read) => [
        read,
        pressPages.filter((each) => each.read === read && each.asked === null).length,
      ])
    );
    const firstUrls = pressPages
      .filter((each) => each.asked === null)
      .map((each) => `${each.read}${each.url}`)
      .join(" | ");
    const slow = tasks
      .filter((task) => task.duration > 200)
      .map((task) => `${Math.round(task.startTime - pressedAt)}+${Math.round(task.duration)}`)
      .join(", ");
    const readings = [
      { description: firstUrls, type: "first pages" },
      { description: `${slow}; Show more at ${clicks.join(", ")}`, type: "tasks over 200 ms" },
      {
        description: `${firstRows === null ? "none" : Math.round(firstRows)} ms`,
        type: "first rows",
      },
      { description: `${Math.round(pressBytes / 1024)} KiB`, type: "bytes the press read" },
      { description: `${drawn.length} rows, ${pages.length} pages`, type: "rows drawn" },
      { description: `${full} of ${drawn.length} rows`, type: "rows drawn in full" },
      { description: moved.map((px) => Math.round(px)).join(" "), type: "Show more moves (px)" },
      {
        description: `${home} px from the top after Home, ${end} px from the end after End`,
        type: "Home and End",
      },
      { description: `${heldFrames}`, type: "frames that showed a held row" },
      { description: `${movedFrames}`, type: "frames where the list moved with no scroll" },
      {
        description: `${opened} ms, its replies ${form === "line" ? "folded, opened by their line" : "open"}`,
        type: "the largest thread open",
      },
      {
        description: `${tasks.length} long tasks, the longest ${Math.round(longest)} ms`,
        type: "long tasks",
      },
    ];
    test.info().annotations.push(...readings);
    console.log(
      readings.map(({ description, type }) => `THREADS ${type}: ${description}`).join("\n")
    );

    expect.soft(firstRows, "the first rows draw within 10 s of the press").not.toBeNull();
    expect.soft(firstRows ?? Number.POSITIVE_INFINITY).toBeLessThanOrEqual(FIRST_SCREEN_MS);
    expect.soft(firstPages, "the press reads one first page of each kind").toEqual({
      asks: 1,
      comments: 1,
      messages: 1,
    });
    expect.soft(pressBytes, "the press reads at most 625 KiB").toBeLessThanOrEqual(PRESS_BYTES);
    expect
      .soft(
        LIST_READS.map((read) =>
          pages.some((each) => each.read === read && each.status === 200 && each.next === null)
        ),
        "every read is walked to its end"
      )
      .toEqual([true, true, true]);
    expect
      .soft(
        {
          extra:
            drawn.filter((id) => !returned.has(id)).length + drawn.length - new Set(drawn).size,
          missing: [...returned].filter((id) => !drawn.includes(id)).length,
        },
        `every thread the reads returned is drawn (${returned.size} returned, ${drawn.length} drawn)`
      )
      .toEqual({ extra: 0, missing: 0 });
    expect
      .soft(Math.max(0, ...moved), "Show more leaves the oldest drawn row within 1 px")
      .toBeLessThanOrEqual(1);
    expect.soft({ end, home }, "Home reaches the top and End the end").toEqual({ end: 0, home: 0 });
    expect.soft(heldFrames, "no frame shows a held row on the screen").toBe(0);
    expect.soft(movedFrames, "the list moves only when the reader scrolls").toBe(0);
    expect
      .soft(full, `the list draws in full only the rows near the screen, at most ${FULL_ROWS}`)
      .toBeLessThanOrEqual(FULL_ROWS);
    expect.soft(longest, "no long task over 500 ms").toBeLessThanOrEqual(LONG_TASK_MS);
    expect.soft(watch.errors, "the page records no error").toEqual([]);
  } finally {
    await context.close();
  }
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

  test.beforeAll(async () => {
    test.setTimeout(ROW_MS);
    await resetDatabase();
    seed = await seedLargeConversation();
  });

  // SLOW(>=2s): walks every thread of the largest issue's Threads tab and opens its largest thread
  test("at 1440 px the Threads tab of the largest issue draws its first rows within 10 s, reaches every thread and opens the largest within 10 s, with no long task over 500 ms", async ({
    browser,
  }) => {
    test.setTimeout(ROW_MS);
    await threadsHoldTheLargestIssue(browser, seed, DESKTOP);
  });

  // SLOW(>=2s): walks every thread of the largest issue's Threads tab and opens its largest thread
  test("at 390 px the Threads tab of the largest issue draws its first rows within 10 s, reaches every thread and opens the largest within 10 s, with no long task over 500 ms", async ({
    browser,
  }) => {
    test.setTimeout(ROW_MS);
    await threadsHoldTheLargestIssue(browser, seed, PHONE);
  });
});
