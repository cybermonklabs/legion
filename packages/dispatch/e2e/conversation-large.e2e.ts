/** @stack real the tab walks every page of the server's paged comments route and reads the issue's
 *  asks, messages and handoffs over 3,500 comments the server holds, and the rows bound the wall
 *  clock from the press, which neither a recording nor a builder can stand in for */
import type { CommentThreadPage } from "@legion/contracts";

import { getMyState, putIssueState } from "./api";
import { type LargeConversation, seedLargeConversation } from "./conversation-large-seed";
import { type PaceReading, readPace } from "./machine-pace";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { sqlLiteral } from "./seed";
import { type Browser, devices, expect, type Page, type Response, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

/*
 * The Conversation of the largest issue in production. The tab reads the paged comments route
 * (`GET /api/v1/issues/{key}/comments?order=activity`, `{threads, before, remaining}`, which
 * holds no comment on an ask: those come with the asks read) across every page, and draws the
 * cards in small steps: a tab that read every comment in one request and drew a card for each
 * thread at once would draw them all in one synchronous React commit, one task of seconds on an
 * issue this large.
 *
 * The rows read the issue `conversation-large-seed.ts` writes: that issue's proportions with a
 * margin above its 2,830 comments (1,125 comment threads, 2,025 replies, 350 comments on asks),
 * and its 85 asks, 12 message threads and 58 handoffs. Each row counts what the tab draws against
 * that seed, card by card: every top-level card of the list `Conversation turns` carries its
 * conversation's id in `data-turn` (`conversationItemId`, `<kind>:<id>`, on the `li` that
 * `CommentTurn`, `MessageTurn`, `HandoffTurn`, `TargetedMessageCard` and the ask's row each draw),
 * so a count that matched while a kind was missing, doubled or replaced cannot pass. Rows A and B
 * also count the threads of every page of the paged route the page read, against the seed's
 * roots, and that its walk reached the page whose `before` is null; they bound the draw at 10 s
 * from the press and every long task of the page from the press on at 500 ms, and fail on any
 * error the page records. Row C makes the comments read fail and holds the tab to saying so while
 * it draws the asks, messages and handoffs the other reads returned.
 *
 * Each row reads a wall clock, so the file runs in the `chromium-alone` project, with the machine
 * to itself (`clockSpecNames` in `e2e/configurations.ts`): `bun run e2e --
 * --project=chromium-alone e2e/conversation-large.e2e.ts --workers=1`.
 *
 * The three rows read one seed, written once before the first of them: the seed takes about a
 * minute, most of it the block index's drain, and rows that each wrote their own would pay it
 * three times. So the rows are one serial group, which replaces the suite's reset before every row
 * (`freshDatabase`, `e2e/test.ts`) with none; its `beforeAll` empties the database once
 * (`resetDatabase`) and then seeds, with five minutes for both. The rows run in order in the
 * worker that seeded, and a row that fails skips the rows after it. Each row still opens a
 * browser context and a page of its own, signed in as alice, and closes them. The page writes
 * alice's read marks as she reads, of the issue and of each thread she wrote in (`ReaderMarks`),
 * so a `beforeEach` puts them back as the seed left them: each row opens the issue with what she
 * had read before any row, as a row on a seed of its own would, and pays those marks' writes and
 * the redraws their answers make in its own measured window.
 *
 * The press is a timer of the page's own that clicks the tab, as `agent-workspace-timing.e2e.ts`
 * presses its toggle, for the reason it gives: a Playwright click takes a trace snapshot of the
 * page either side of itself, which here is a snapshot of a thousand cards in the window measured,
 * and from the timer the press and whatever the page does in that task are one task of the page's
 * own, which the browser reports as a long one when it is.
 *
 * The draw is read in the page for the same reason. Every Playwright action takes a trace snapshot
 * of the page, which walks the whole document in the page's own main thread: a read of the list
 * every 100 ms from the test would spend seconds of the measured window, the test's work and not
 * the tab's. So the timer that presses also installs an observer of the document, which records
 * the page's clock the first time the list holds every card of the seed and no other, and what
 * the list holds at the bound; the row waits for that record with one action and reads it once.
 */

// The rows measure the page's own main thread, and a trace measures into it: every Playwright
// action, a `waitForFunction` and an `evaluate` included, takes a trace snapshot that walks the
// whole document in that thread. The snapshot at the end of `drawnInPage`'s wait would be a task
// of hundreds of milliseconds after the draw, inside the window the rows measure. So no row of
// this file is traced.
test.use({ trace: "off" });

declare global {
  interface Window {
    /** Every long task the page has run since its first script, as the browser reported it. */
    __conversationLongTasks?: { duration: number; startTime: number }[];
    /** The draw as the page read it from the press on (`pressConversation`). */
    __conversationDraw?: {
      /** Milliseconds from the press to the first time the list held every card and no other. */
      every?: number;
      /** The list at the bound, or where it held every card before it, that many ms after the
       *  press. */
      inBound?: { at: number; ids: string[] };
      /** The list where the record ended. */
      last?: string[];
      /** Whether `DRAW_WATCH_MS` have passed with no read that held every card. */
      done?: boolean;
    };
  }
}

/** How long the hook has for the seed's minute (`test.beforeAll`, below), and each row for its
 *  reads and bounds. */
const ROW_MS = 300_000;

/** How long after the press the tab has to draw every card. */
const DRAW_BOUND_MS = 10_000;

/** How long a row goes on reading the list past that bound, so a failure says when the tab did
 *  draw every card. */
const DRAW_WATCH_MS = 60_000;

/** The longest a task of the page may run from the press on. */
const LONG_TASK_MS = 500;

/** How long a row goes on recording the page's tasks once every card is drawn: the newest card on
 *  screen for a second writes the issue's read mark (`useDwell` in `ConversationTab.tsx`), whose
 *  answer draws the cards' unread marks again, which is work of the press too. */
const AFTER_DRAW_MS = 3_000;

/** How long row C waits for the tab to say the comments read failed: the page asks a failed read
 *  twice more, 500 ms apart, before it shows the failure (`queryRetry`, `api/query-client.ts`). */
const FAILED_READ_MS = 30_000;

/** The widths of rows A and C. */
const DESKTOP = { viewport: { height: 900, width: 1_440 } };

/** Row B's context: the iPhone 13's settings, 390 px wide, in this project's engine. */
const { defaultBrowserType: _engine, ...PHONE } = devices["iPhone 13"];

/** What a row names a context's settings by. */
type ContextOptions = Parameters<typeof asUser>[2];

/** One answer of the paged comments route, as the page read it. */
interface CommentPage {
  /** The `before` the request named; null on the first page. */
  readonly asked: string | null;
  readonly status: number;
  /** The root of each thread the page answered. */
  readonly threads: readonly string[];
  /** The page's own `before`: null on the last page, and undefined where no body was read. */
  readonly before: string | null | undefined;
  /** Why no body was read, where none was. */
  readonly unread?: string;
}

/** What a row records of a page from before its first load on. */
interface PageWatch {
  /** Every error the page recorded, with the wall clock it reached this process at. */
  readonly errors: { readonly at: number; readonly text: string }[];
  /** Every answer of the paged comments route, once each has been read. */
  pages(): Promise<CommentPage[]>;
}

/** One answer of the paged comments route, read once its body has arrived. */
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

/**
 * Installs, before the page's own scripts, an observer of every long task the page runs (buffered,
 * so the tasks before it was installed count too), and records every error the page throws or
 * logs, a `crash` among them, and every answer of the paged comments route of `key`.
 */
async function watchPage(page: Page, key: string): Promise<PageWatch> {
  await page.addInitScript(() => {
    const tasks: { duration: number; startTime: number }[] = [];
    window.__conversationLongTasks = tasks;
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) {
        tasks.push({ duration: entry.duration, startTime: entry.startTime });
      }
    }).observe({ buffered: true, type: "longtask" });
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
      url.searchParams.get("order") === "activity"
    ) {
      read.push(commentPage(response, url));
    }
  });
  return { errors, pages: () => Promise.all(read) };
}

/** Opens the issue at its own address, which shows its default tab, and waits until the page has
 *  settled: its title and the Conversation tab shown and nothing in flight (`expectLoadSettled`). */
async function openIssue(page: Page, seed: LargeConversation): Promise<void> {
  const requests = watchApiRequests(page);
  await page.goto(`/issues/${seed.key}`);
  await expect(page.getByRole("heading", { level: 1, name: seed.title })).toBeVisible();
  await expect(page.getByRole("tab", { name: "Conversation" })).toBeVisible();
  await expectLoadSettled(requests);
}

/** Presses the Conversation tab from a timer of the page's own (the file's head says why), and
 *  answers the page's clock (`performance.now()`) at the press. Given the card ids a row expects,
 *  that same task installs the page's reading of the draw (`window.__conversationDraw`): an
 *  observer of the document that records when the list `Conversation turns` first holds exactly
 *  those cards, a timer at `DRAW_BOUND_MS` that records what it holds then, and one at
 *  `DRAW_WATCH_MS` that ends the record. */
function pressConversation(page: Page, expected: readonly string[] = []): Promise<number> {
  return page.getByRole("tab", { name: "Conversation" }).evaluate(
    (tab: HTMLElement, { bound, expected, watch }) => {
      const pressed = Promise.withResolvers<number>();
      setTimeout(() => {
        const at = performance.now();
        if (expected.length > 0) {
          const want = new Set(expected);
          const record: NonNullable<Window["__conversationDraw"]> = {};
          window.__conversationDraw = record;
          const list = () => document.querySelector('ol[aria-label="Conversation turns"]');
          const turns = () =>
            Array.from(
              list()?.querySelectorAll<HTMLElement>(":scope > li") ?? [],
              (card) => card.dataset.turn ?? ""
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
        }
        pressed.resolve(at);
        tab.click();
      });
      return pressed.promise;
    },
    { bound: DRAW_BOUND_MS, expected, watch: DRAW_WATCH_MS }
  );
}

/** The `data-turn` of each top-level card of the list `Conversation turns`, and the page's clock
 *  when they were read. It reads the list by its label rather than its role, since a role query
 *  walks a page of a thousand cards for every name it computes. */
function drawnTurns(page: Page): Promise<{ at: number; ids: string[] }> {
  return page.evaluate(() => ({
    at: performance.now(),
    ids: Array.from(
      document.querySelectorAll<HTMLElement>('ol[aria-label="Conversation turns"] > li'),
      (card) => card.dataset.turn ?? ""
    ),
  }));
}

/** The cards of `ids` that `expected` does not hold, and the ones of `expected` that `ids` does
 *  not hold. */
function differ(ids: readonly string[], expected: ReadonlySet<string>) {
  const drawn = new Set(ids);
  return {
    extra: ids.filter((id) => !expected.has(id)).length + (ids.length - drawn.size),
    missing: [...expected].filter((id) => !drawn.has(id)).length,
  };
}

/** The kinds of the list's top-level cards, in the order a failure counts them. */
const CARD_KINDS = ["comment", "ask", "message", "handoff"] as const;
type CardKind = (typeof CARD_KINDS)[number];

/** The card ids of `seed`'s conversations of each kind named. */
function cardsOf(seed: LargeConversation, kinds: readonly CardKind[]): Set<string> {
  const ids = {
    ask: seed.asks,
    comment: seed.roots,
    handoff: seed.handoffs,
    message: seed.messages,
  };
  return new Set(kinds.flatMap((kind) => ids[kind].map((id) => `${kind}:${id}`)));
}

/** How many of `ids` are cards of each kind, as a failure names them. */
function byKind(ids: readonly string[]): string {
  return CARD_KINDS.map(
    (kind) => `${ids.filter((id) => id.startsWith(`${kind}:`)).length} ${kind}`
  ).join(", ");
}

/** The reading of one draw: when, after the press, the list first held exactly `expected`, what
 *  it held at `DRAW_BOUND_MS` (or when it held every card, where that was sooner), and what it
 *  held when the reading ended. */
interface Drawn {
  /** Milliseconds from the press to the first time the list held every card and no other, or
   *  undefined where it did not within `DRAW_WATCH_MS`. */
  readonly every: number | undefined;
  /** The list within `DRAW_BOUND_MS` of the press, and its milliseconds after it. */
  readonly inBound: { readonly at: number; readonly ids: readonly string[] };
  /** The cards of the read the watch ended on. */
  readonly last: readonly string[];
}

/** Waits, with one action that asks the page once a second, until the page's reading of the
 *  draw (`pressConversation`) holds every card or `DRAW_WATCH_MS` have passed, and answers the
 *  reading that wait ended on. */
async function drawnInPage(page: Page): Promise<Drawn> {
  const finished = await page.waitForFunction(
    () => {
      const record = window.__conversationDraw;
      return record !== undefined && (record.every !== undefined || record.done === true)
        ? record
        : false;
    },
    undefined,
    { polling: 1_000, timeout: DRAW_WATCH_MS + 5_000 }
  );
  // The wait answers with the function's first truthy return, the finished record.
  const record = (await finished.jsonValue()) as NonNullable<Window["__conversationDraw"]>;
  return {
    every: record.every,
    inBound: record.inBound ?? { at: 0, ids: [] },
    last: record.last ?? [],
  };
}

/** Every long task the page ran from `pressedAt` on, read once `AFTER_DRAW_MS` more have passed in
 *  the page: the browser hands an entry to the observer only once its task has ended. */
async function longTasksFrom(
  page: Page,
  pressedAt: number
): Promise<{ duration: number; startTime: number }[]> {
  // The record is read after the page has run its settle, so every entry has arrived by then.
  const tasks = await page.evaluate(async (settle) => {
    const settled = Promise.withResolvers<void>();
    setTimeout(settled.resolve, settle);
    await settled.promise;
    return window.__conversationLongTasks ?? null;
  }, AFTER_DRAW_MS);
  if (tasks === null) throw new Error("the page's long-task observer never started");
  return tasks.filter((task) => task.startTime >= pressedAt);
}

/*
 * The rows' readings of the machine's pace and of each step's time, one a line: `ROW1626_PACE `
 * and a JSON object with the row (A at 1440 px, B at 390 px, C the failed comments read) and its
 * kind: "step", a call's milliseconds as this process waited for it; "pace", one pace draw's, and
 * "loop", the plants' loop's, each as the page timed it; "draw", the draw's own readings; "row",
 * the row's milliseconds from its hook on. Each line goes to this process's stdout as soon as it
 * is read: the list reporter prints it and the JSON reporter keeps it on the row's result, so one
 * parser reads the same lines from either, and a row that ends early has still printed what it
 * read before.
 */

interface HookTime {
  readonly at: number;
  readonly ms: number;
}

interface PaceReport {
  timed<T>(name: string, call: () => Promise<T>): Promise<T>;
  pace(when: "after" | "before"): (reading: PaceReading) => void;
  line(fields: Readonly<Record<string, boolean | number | string | null>>): void;
  done(): void;
}

const tenths = (ms: number) => Math.round(ms * 10) / 10;

function paceReport(row: "A" | "B" | "C", hook: HookTime): PaceReport {
  const line: PaceReport["line"] = (fields) => {
    console.log(`ROW1626_PACE ${JSON.stringify({ row, ...fields })}`);
  };
  const step = (name: string, ms: number) => {
    line({ kind: "step", ms: tenths(ms), step: name });
  };
  step("beforeEach (restoreReaderMarks)", hook.ms);
  return {
    done: () => {
      line({ kind: "row", ms: tenths(performance.now() - hook.at) });
    },
    line,
    pace: (when) => (reading) => {
      if (reading.kind === "step") {
        step(`pace ${when}: ${reading.step}`, reading.ms);
      } else {
        line({ ...reading, ms: tenths(reading.ms), pace: when });
      }
    },
    async timed<T>(name: string, call: () => Promise<T>): Promise<T> {
      const started = performance.now();
      try {
        return await call();
      } finally {
        step(name, performance.now() - started);
      }
    },
  };
}

/**
 * Rows A and B: opens the issue of `seed` in a context of `options`, presses Conversation, and
 * holds the tab to the check: every card drawn within 10 s of the press, every page of the paged
 * comments route read, no long task over 500 ms from the press on, and no error. Each assertion
 * is soft, so a failure reports every reading, and each reading is kept on the result.
 */
async function drawsEveryCardInBounds(
  browser: Browser,
  seed: LargeConversation,
  options: ContextOptions,
  report: PaceReport
): Promise<void> {
  const expected = cardsOf(seed, CARD_KINDS);
  // In a context of its own, closed before the issue opens, so it runs through no window the row
  // measures.
  await readPace(browser, report.pace("before"), { loop: true });
  const context = await report.timed("asUser", () => asUser(browser, "alice", options));
  try {
    const page = await report.timed("context.newPage", () => context.newPage());
    const watch = await report.timed("watchPage", () => watchPage(page, seed.key));
    await report.timed("openIssue", () => openIssue(page, seed));
    const pressedWall = Date.now();
    // The page's clock at the press, which every reading after it is timed from.
    const pressedAt = await report.timed("the press", () => pressConversation(page, [...expected]));
    const drawn = await report.timed("the draw's wait", () => drawnInPage(page));
    const tasks = await report.timed("long tasks", () => longTasksFrom(page, pressedAt));
    const pages = await report.timed("pages walk", () => watch.pages());

    const { extra, missing } = differ(drawn.inBound.ids, expected);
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
        ? `no read within ${DRAW_WATCH_MS / 1000} s held every one`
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
        description: `${pages.length} pages, ${walked.size} threads`,
        type: "pages of the paged comments route",
      },
      { description: `${watch.errors.length}`, type: "errors the page recorded" },
    ];
    test.info().annotations.push(...readings);
    console.log(
      readings.map(({ description, type }) => `LARGE ${type}: ${description}`).join("\n")
    );
    report.line({
      cards: expected.size,
      every: drawn.every === undefined ? null : tenths(drawn.every),
      inBoundAt: tenths(drawn.inBound.at),
      inBoundCards: drawn.inBound.ids.length,
      kind: "draw",
      lastPageAsked: pages.at(-1)?.asked ?? null,
      lastPageBefore: pages.at(-1)?.before ?? null,
      lastPageStatus: pages.at(-1)?.status ?? null,
      longTasks: tasks.length,
      longestTaskAt: tenths(longest.startTime - pressedAt),
      longestTaskMs: tenths(longest.duration),
      pages: pages.length,
      walkEndedOnNull: pageFaults.endedOnNull,
    });

    expect
      .soft(
        drawn.every ?? Number.POSITIVE_INFINITY,
        `the tab drew ${drawn.inBound.ids.length} of the seed's ${expected.size} cards (${byKind(drawn.inBound.ids)} of ${byKind([...expected])}) by its last read within ${DRAW_BOUND_MS} ms of the press, at ${Math.round(drawn.inBound.at)} ms: ${missing} missing and ${extra} not the seed's; ${everyAt}`
      )
      .toBeLessThanOrEqual(DRAW_BOUND_MS);
    expect
      .soft(
        pageFaults,
        `the page read ${pages.length} pages of GET /api/v1/issues/${seed.key}/comments?order=activity (status ${statuses || "none"}), holding ${walked.size} threads where the seed wrote ${roots.size}`
      )
      .toEqual({ endedOnNull: true, extra: 0, missing: 0, notFollowed: 0, unread: 0 });
    expect
      .soft(
        longest.duration,
        `from the press on the page ran ${tasks.length} long tasks, ${over.length} of them over ${LONG_TASK_MS} ms, ${held} ms in all; the longest ran ${Math.round(longest.duration)} ms from ${Math.round(longest.startTime - pressedAt)} ms after the press`
      )
      .toBeLessThanOrEqual(LONG_TASK_MS);
    expect
      .soft(
        watch.errors.map(({ at, text }) => `${at - pressedWall} ms from the press: ${text}`),
        `the page recorded ${watch.errors.length} errors`
      )
      .toEqual([]);
    // The list the reading counted is the one the page names `Conversation turns`.
    await report.timed("list count", () =>
      expect
        .soft(page.getByRole("list", { name: "Conversation turns" }).locator(":scope > li"))
        .toHaveCount(drawn.last.length)
    );
    // Off the issue before the second pace, so its socket and timers run through no reading.
    await report.timed("about:blank", () => page.goto("about:blank"));
    await readPace(browser, report.pace("after"));
  } finally {
    await report.timed("context close", () => context.close());
  }
}

/** What alice's page writes of its own as she reads the issue: her read mark of the issue
 *  (`user_issue_state.last_read_seq`), which the Conversation's newest card and the outline's end
 *  write once on screen for a second (`ConversationTab.tsx`, `IssueReadMark.tsx`), and her read
 *  mark of each thread she wrote in (`user_threads.read_through`), which a thread's newest reply
 *  writes the same way wherever the page draws the thread (`useMarkThreadRead`). */
interface ReaderMarks {
  /** The issue's, 0 where she holds none: the page reads no row and a row of 0 alike
   *  (`stateForIssue`). */
  readonly issue: number;
  /** Each thread's, as a JSON array of `{ thread_id, read_through }` on one line (`jsonb`). */
  readonly threads: string;
}

/** Alice's marks on the issue `key` as they stand. */
async function readerMarks(key: string): Promise<ReaderMarks> {
  const [state, threads] = await Promise.all([
    getMyState("alice"),
    sql(
      `select coalesce(jsonb_agg(jsonb_build_object('thread_id', thread_id, 'read_through', read_through)), '[]') from user_threads where login = 'alice' and issue_key = ${sqlLiteral(key)}`
    ),
  ]);
  return { issue: state[key]?.last_read_seq ?? 0, threads };
}

/** Puts alice's marks on the issue `key` back to `marks`: the issue's through its own route, which
 *  takes any position, and each thread's in its table, since a thread's route only moves a mark
 *  forward (`PUT /api/v1/me/threads/{id}/read`). */
async function restoreReaderMarks(key: string, marks: ReaderMarks): Promise<void> {
  await Promise.all([
    putIssueState(key, { last_read_seq: marks.issue }),
    sql(
      `update user_threads set read_through = saved.read_through from jsonb_to_recordset(${sqlLiteral(marks.threads)}::jsonb) as saved(thread_id uuid, read_through timestamptz) where user_threads.login = 'alice' and user_threads.thread_id = saved.thread_id`
    ),
  ]);
}

// The three rows read the one seed the hook below writes (the file's head says why).
test.describe(() => {
  // The rows run in order in the worker that ran the hook, so each reads the database it seeded.
  test.describe.configure({ mode: "serial" });
  test.use({
    // No reset before each row: the hook empties the database once, before the seed every row
    // reads.
    // Playwright refuses a first argument that is not a destructuring pattern.
    // biome-ignore lint/correctness/noEmptyPattern: the override takes no fixture.
    freshDatabase: async ({}, use) => {
      await use(undefined);
    },
  });

  /** The issue every row reads, written by the hook before the first row. */
  let seed: LargeConversation;
  /** Alice's marks on it as the seed left them, before any row read it. */
  let marks: ReaderMarks;
  let hook: HookTime;
  let rowReport: PaceReport | undefined;

  test.beforeAll(async () => {
    test.setTimeout(ROW_MS);
    await resetDatabase();
    seed = await seedLargeConversation();
    marks = await readerMarks(seed.key);
  });

  // Each row opens the issue with what alice had read before any row: the marks the row before
  // it wrote go back as the seed left them, and the large content is written once all the same.
  test.beforeEach(async () => {
    rowReport = undefined;
    const at = performance.now();
    await restoreReaderMarks(seed.key, marks);
    hook = { at, ms: performance.now() - at };
  });

  test.afterEach(() => {
    rowReport?.done();
  });

  // SLOW(>=2s): reads the draw of every card of the largest issue's Conversation from the press
  // on, and the page's tasks for 3 s after it.
  test("at 1440 px the Conversation of the largest issue draws every card within 10 s of the press, with no long task over 500 ms and no error", async ({
    browser,
  }) => {
    test.setTimeout(ROW_MS);
    rowReport = paceReport("A", hook);
    await drawsEveryCardInBounds(browser, seed, DESKTOP, rowReport);
  });

  // SLOW(>=2s): reads the draw of every card of the largest issue's Conversation from the press
  // on, and the page's tasks for 3 s after it.
  test("at 390 px the Conversation of the largest issue draws every card within 10 s of the press, with no long task over 500 ms and no error", async ({
    browser,
  }) => {
    test.setTimeout(ROW_MS);
    rowReport = paceReport("B", hook);
    await drawsEveryCardInBounds(browser, seed, PHONE, rowReport);
  });

  // SLOW(>=2s): opens the largest issue, then waits out the page's retries of the failed comments
  // read.
  test("when the largest issue's comments read fails, its Conversation says so and draws the asks, messages and handoffs the other reads returned", async ({
    browser,
  }) => {
    test.setTimeout(ROW_MS);
    const report = paceReport("C", hook);
    rowReport = report;
    const expected = cardsOf(seed, ["ask", "message", "handoff"]);
    const context = await report.timed("asUser", () => asUser(browser, "alice", DESKTOP));
    try {
      const page = await report.timed("context.newPage", () => context.newPage());
      const path = `/api/v1/issues/${encodeURIComponent(seed.key)}/comments`;
      // Every read of the comments, whatever its query, fails for the whole row; a write goes on.
      await report.timed("page.route", () =>
        page.route(
          (url) => url.pathname === path,
          (route) =>
            route.request().method() === "GET"
              ? route.fulfill({
                  body: JSON.stringify({ code: "SERVER_ERROR", error: "boom" }),
                  contentType: "application/json",
                  status: 500,
                })
              : route.fallback()
        )
      );
      await report.timed("openIssue", () => openIssue(page, seed));
      await report.timed("the press", () => pressConversation(page));
      const panel = page.getByRole("tabpanel", { name: "Conversation" });
      await report.timed("the failure and the other cards", () =>
        Promise.all([
          expect
            .soft(
              panel.getByText("Could not load the comments."),
              "the Conversation says its comments read failed"
            )
            .toBeVisible({ timeout: FAILED_READ_MS }),
          expect.soft
            .poll(
              async () => {
                const drawn = await drawnTurns(page);
                return { drawn: byKind(drawn.ids), ...differ(drawn.ids, expected) };
              },
              {
                message: `the Conversation draws the seed's ${byKind([...expected])} cards and no other`,
                timeout: FAILED_READ_MS,
              }
            )
            .toEqual({ drawn: byKind([...expected]), extra: 0, missing: 0 }),
        ])
      );
      const texts = await report.timed("what the Conversation said", () =>
        panel.getByText(/^Could not load/).allTextContents()
      );
      const said = texts.join(" | ");
      test.info().annotations.push({ description: said, type: "what the Conversation said" });
      console.log(`LARGE what the Conversation said: ${said}`);
    } finally {
      await report.timed("context close", () => context.close());
    }
  });
});
