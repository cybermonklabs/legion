/** Threads' rows read what the server stores and counts: 880 threads written through its routes,
 *  the pages, searches, filters and sorts its thread routes answer, the reads a cold load sends,
 *  each kind of thread's record and the agents' registry, which a recording would freeze. */

import type { Locator, Page } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { replyToMessageDelivery } from "./api";
import { literal } from "./dashboard-support";
import { control, openDisplayMenu, openFilterPanel } from "./filters";
import { replyRowId } from "./inbox-threads";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { auditThreads, findingLines } from "./threads-audit";
import {
  type AddressQuery,
  type AskStateFilter,
  BACK_TO_LIST,
  BOUNDARY_WIDTHS,
  CHOOSER_AGENTS,
  CLEAR_FILTERS,
  CLEAR_SEARCH,
  CLOSE_SEARCH,
  chooseAgent,
  chooserList,
  chooserSearch,
  chooserTrigger,
  clearFiltersButton,
  coldLoad,
  drawnRowIds,
  everyPageIds,
  expectAddress,
  expectCount,
  expectPointer,
  expectRows,
  expectThreadsFill,
  FILTER,
  filterChip,
  filterTrigger,
  gotoThreads,
  headKind,
  headState,
  KIND_FILTER_WORDS,
  KINDS,
  LARGEST_THREADS,
  type LargestIssue,
  LONG_THREAD_ENTRIES,
  MANY_AGENTS,
  MESSAGE,
  NO_FILTER_MATCH,
  NO_MATCH_WORD,
  newThreadButton,
  newThreadPanel,
  noMatchLine,
  ORDER_REPLIES,
  OTHER,
  openedRecord,
  PAGE_ROWS,
  pickFilter,
  pickSort,
  R1_SIZES,
  READER,
  REPLY,
  readMessage,
  recordHead,
  recordTextboxes,
  registryName,
  SEARCH_WORD,
  SEND,
  type SeededThread,
  SORT_BY,
  SORT_ORDER,
  STATE_FILTER_WORDS,
  searchBox,
  searchHits,
  seedChooserAgents,
  seedKind,
  seedLargestIssue,
  seedManyAgents,
  seedViews,
  seedWidthIssue,
  showView,
  shutFilterPanel,
  sizeAt,
  sortThreads,
  THREAD_ORDER_SECTION,
  THREADS_VIEWS,
  type ThreadKind,
  threadOrderControl,
  threadRow,
  threadRows,
  threadsBar,
  threadsEmpty,
  threadsPageAt,
  threadsPath,
  threadsView,
  toAgent,
  VIEW,
} from "./threads-design";
import { openInPane, verticalOrder } from "./threads-order";

/**
 * Threads' reviewed design (dispatch://INFRA-6935), read on the real stack: the inventory rows of
 * plan v21's "The tests named before code" (lines 88-117), each titled as the plan words it, and
 * the six rows of c-built, each on the largest issue of R1 at its real thread count
 * (`seedLargestIssue`). The row "every fault of R1 has its row" needs no browser and stands in
 * `e2e/__tests__/threads-faults.test.ts`.
 *
 * The rows are written before the view and read it only through the contract
 * `e2e/threads-design.ts` states in its head comment. The rows of c-built and every file they
 * import load at `main`, so the tester runs them there (the plan's "Testing"): they import only the
 * harness, existing e2e helpers, `threads-design.ts`, `threads-audit.ts` and `web/src` modules that
 * exist on `main`, and every word they read is a literal of the content decision.
 *
 * A row with a case for each width is a `describe` of the row's title holding one test a case, so
 * a run shows case by case which held; a row whose seed is the largest issue reads its cases as
 * steps of one test with soft assertions, so the seed is written once.
 */

/** How long a row on the largest issue may take: its seed sends about 1,130 requests through the
 *  harness's routes, ten at a time (`seedLargestIssue`), and with the 858-entry thread about
 *  1,990, which a loaded CI leg takes minutes over. */
const LARGEST_ROW_MS = 900_000;
const LONGEST_ROW_MS = 1_500_000;

/** The most requests and the most bytes of JSON a cold load sends and reads (plan line 105: R40,
 *  INFRA-5704 R15). */
const COLD_LOAD_REQUESTS = 40;
const COLD_LOAD_JSON_BYTES = 2_000_000;

/** How long New thread's list may take to draw every agent (plan line 106). */
const CHOOSER_OPENS_WITHIN_MS = 1_000;

/** The reader's project use: whether the project's own page has a coarse pointer. */
function projectTouch(): boolean {
  return test.info().project.use.hasTouch === true;
}

/** The list of `key` under All, at the address with `query` besides. */
function allList(key: string, query: AddressQuery = {}): string {
  return threadsPath(key, undefined, { choice: "all", ...query });
}

/** The ids of `threads` of `kind`. */
function idsOf(
  threads: readonly SeededThread[],
  keep: (thread: SeededThread) => boolean
): Set<string> {
  return new Set(threads.filter(keep).map((thread) => thread.id));
}

/** Fails unless every row the list draws is one of `allowed`. */
async function expectRowsAmong(
  page: Page,
  allowed: ReadonlySet<string>,
  where: string
): Promise<void> {
  const drawn = await drawnRowIds(page);
  expect(
    drawn.filter((id) => !allowed.has(id)),
    `${where}: rows that do not belong`
  ).toEqual([]);
}

/** Opens the first row the list draws, then goes back to the list by "Back to the list". */
async function openFirstRowAndBack(page: Page): Promise<void> {
  const [first] = await drawnRowIds(page);
  if (first === undefined) throw new Error("the list draws no row to open");
  await threadRow(page, first).getByRole("link").click();
  await expect(openedRecord(page), "the row opens its record").toBeVisible();
  await threadsView(page).getByRole("button", { exact: true, name: BACK_TO_LIST }).click();
  await expect(threadRows(page).first(), "Back to the list shows the list").toBeVisible();
}

/** Opens the first row the list draws, then goes back with the browser's Back. */
async function openFirstRowAndGoBack(page: Page): Promise<void> {
  const [first] = await drawnRowIds(page);
  if (first === undefined) throw new Error("the list draws no row to open");
  await threadRow(page, first).getByRole("link").click();
  await expect(openedRecord(page), "the row opens its record").toBeVisible();
  await page.goBack();
  await expect(threadRows(page).first(), "Back shows the list").toBeVisible();
}

/** Opens the page's own address in a page of its own, as a copied address opens, and answers it. */
async function openCopied(page: Page): Promise<Page> {
  const copied = await page.context().newPage();
  await copied.setViewportSize(sizeAt(1440));
  await gotoThreads(copied, page.url());
  return copied;
}

/** Fails unless `menu`'s section `section` has `choice` checked. */
async function expectChosen(menu: Locator, section: string, choice: string): Promise<void> {
  await expect(
    menu.getByRole("group", { name: section }).getByRole("radio", { name: choice }),
    `View's ${section} marks ${choice}`
  ).toBeChecked();
}

// SLOW(>=2s): each case seeds an issue of its own and opens its record cold at 1440 px.
test.describe("every kind of thread R37 names draws its frame, its kind word and its box", () => {
  for (const kind of KINDS) {
    test(kind, async ({ context, page }) => {
      // A kind of R37 with no case here would leave its record unread.
      expect(KINDS, "the row holds a case for each of R37's fifteen kinds").toHaveLength(15);
      const seed = await seedKind(kind);
      console.log(`seedKind ${kind}: ${seed.requests} requests`);
      await withIssuePage(context, READER);
      await page.setViewportSize(sizeAt(1440));
      await gotoThreads(page, threadsPath(seed.key, seed.record, { choice: seed.choice }));
      await expect(openedRecord(page), `the ${kind}'s record opens`).toBeVisible();
      const head = recordHead(page);
      await expect(head, `the ${kind}'s record draws the frame's head`).toBeVisible();
      await expect(headKind(head), `the ${kind}'s head names its kind`).toHaveText(seed.kindWord);
      if (seed.stateWord === null) {
        await expect(headState(head), `the ${kind}'s head names no state`).toHaveCount(0);
      } else {
        await expect(headState(head), `the ${kind}'s head names its state`).toHaveText(
          seed.stateWord
        );
      }
      if (seed.closedIssue) {
        // The record is drawn, as the head's wait above read: a closed issue's record holds the
        // reply box only where the issue takes replies, so it holds one box at most, never two.
        const boxes = await recordTextboxes(page).count();
        expect(
          boxes,
          `the ${kind}'s record on a closed issue draws one box at most`
        ).toBeLessThanOrEqual(1);
      } else if (seed.answerBox) {
        await expect(recordTextboxes(page), `the ${kind}'s record draws one box`).toHaveCount(1);
        await expect(
          openedRecord(page).locator("[data-ask-answer]"),
          "an open ask's one box is the card's answer box"
        ).toBeVisible();
      } else {
        await expect(recordTextboxes(page), `the ${kind}'s record draws one box`).toHaveCount(1);
        await expect(recordTextboxes(page), `the ${kind}'s box`).toHaveAccessibleName(REPLY);
      }
    });
  }
});

// SLOW(>=2s): each case seeds two pages of notes and opens the list and a record cold.
test.describe("at every width of R1 Threads' column takes the whole width the shell gives it", () => {
  for (const width of [...R1_SIZES.map((size) => size.width), ...BOUNDARY_WIDTHS]) {
    const tags = width < 768 ? " @phone" : "";
    test(`${width} px${tags}`, async ({ browser, context, page }) => {
      const seed = await seedWidthIssue();
      console.log(`seedWidthIssue: ${seed.requests} requests`);
      const opened = await threadsPageAt(
        { browser, context, page },
        test.info(),
        width,
        projectTouch()
      );
      try {
        await expectThreadsFill(opened.page, seed.key, seed.record, width);
      } finally {
        await opened.close();
      }
    });
  }
});

/** The audit row's cases: each width of R1 from 768 px with a fine pointer and 390 px with a
 *  coarse one, as the layouts are drawn, and 1024 px with a coarse pointer (plan line 104). */
const AUDIT_CASES = [
  ...R1_SIZES.map((size) => ({ coarse: size.width < 768, width: size.width })),
  { coarse: true, width: 1024 },
] as const;

// SLOW(>=2s): each case seeds the views' issues and draws all 73 views of the layouts.
test.describe("every view of the layouts is drawn at its six widths with nothing off the design's scale", () => {
  for (const { coarse, width } of AUDIT_CASES) {
    const tags = width < 768 ? " @phone" : "";
    test(`${width} px with a ${coarse ? "coarse" : "fine"} pointer${tags}`, async ({
      browser,
      context,
      page,
    }) => {
      test.setTimeout(LARGEST_ROW_MS);
      const seed = await seedViews();
      console.log(`seedViews: ${seed.requests} requests`);
      const opened = await threadsPageAt({ browser, context, page }, test.info(), width, coarse);
      try {
        await expectPointer(opened.page, coarse);
        for (const view of THREADS_VIEWS) {
          await test.step(`${view.name} at ${width} px`, async () => {
            await expectPointer(opened.page, coarse);
            const drawn = await showView(opened.page, view, seed, width).then(
              () => true,
              (error: unknown) => {
                expect.soft(String(error), `${view.name} at ${width} px is drawn`).toBe("");
                return false;
              }
            );
            if (drawn) {
              const found = findingLines(await auditThreads(opened.page, { coarse }));
              expect.soft(found, `${view.name} at ${width} px: off the design's scale`).toEqual([]);
              await view.undo?.(opened.page);
            }
          });
        }
      } finally {
        await opened.close();
      }
    });
  }
});

// SLOW(>=2s): it writes 880 threads and an 858-entry thread, and opens the list and that thread cold.
test("an 880-thread issue and an 858-entry thread load within 40 requests and 2 MB of JSON, with no read for each row", async ({
  browser,
}) => {
  test.setTimeout(LONGEST_ROW_MS);
  const seed = await seedLargestIssue({ longThread: true });
  const long = seed.longThread;
  if (long === null) throw new Error("the seed wrote no 858-entry thread");
  const list = await coldLoad(browser, allList(seed.key), async (page) => {
    await expectCount(page, LARGEST_THREADS, "the 880-thread list");
    await expect(threadRows(page), "the list draws one page of rows").toHaveCount(PAGE_ROWS);
  });
  console.log(
    `cold list: ${list.requests} requests, ${list.jsonBytes} bytes of JSON, by route ${JSON.stringify(list.byRoute)}`
  );
  const record = await coldLoad(
    browser,
    threadsPath(seed.key, long, { choice: "all" }),
    async (page) => {
      await expect(openedRecord(page), "the 858-entry thread opens").toBeVisible();
      await expect(
        openedRecord(page).getByRole("button", { name: /^Show \d+ earlier replies/ }),
        `the ${LONG_THREAD_ENTRIES}-entry thread folds its earlier replies`
      ).toBeVisible();
    }
  );
  console.log(
    `cold thread: ${record.requests} requests, ${record.jsonBytes} bytes of JSON, by route ${JSON.stringify(record.byRoute)}`
  );
  for (const [what, cost] of [
    ["the list", list],
    ["the thread", record],
  ] as const) {
    expect
      .soft(cost.requests, `${what}'s cold load: requests under /api/`)
      .toBeLessThanOrEqual(COLD_LOAD_REQUESTS);
    expect
      .soft(cost.jsonBytes, `${what}'s cold load: bytes of JSON`)
      .toBeLessThanOrEqual(COLD_LOAD_JSON_BYTES);
    expect
      .soft(
        cost.byRoute.filter((route) => route.count >= PAGE_ROWS),
        `${what}'s cold load: a route read once for each row`
      )
      .toEqual([]);
  }
  expect.soft(list.perThread, "the list's cold load reads a thread by its id").toEqual([]);
  expect
    .soft(record.perThread.length, "the thread's cold load reads threads by their ids")
    .toBeLessThanOrEqual(1);
});

// SLOW(>=2s): it lists 2,000 agents in the fake registry and opens New thread's list over them.
test("New thread's list opens within 1 s with 2,000 agents, and typing the last agent's name finds it", async ({
  context,
  page,
}) => {
  const seed = await seedManyAgents();
  console.log(`seedManyAgents: ${seed.requests} requests for an issue and ${MANY_AGENTS} agents`);
  await withIssuePage(context, READER);
  await page.setViewportSize(sizeAt(1440));
  await gotoThreads(page, allList(seed.key));
  await expect(newThreadButton(page), "the bar draws New thread").toBeVisible();
  // The press and the frame the list holds every agent in are both read on the page's own clock.
  await page.evaluate((wanted) => {
    const timing = window as Window & { threadsChooser?: { drawn?: number; pressed?: number } };
    timing.threadsChooser = {};
    document.addEventListener(
      "pointerdown",
      () => {
        const read = timing.threadsChooser;
        if (read === undefined || read.pressed !== undefined) return;
        read.pressed = performance.now();
        const frame = () => {
          const count = document.querySelectorAll(
            '[role="listbox"][aria-label="Agent options"] [role="option"]'
          ).length;
          if (count >= wanted) read.drawn = performance.now();
          else requestAnimationFrame(frame);
        };
        requestAnimationFrame(frame);
      },
      { capture: true }
    );
  }, MANY_AGENTS);
  await newThreadButton(page).click();
  await expect(chooserList(page).getByRole("option"), "one option per agent").toHaveCount(
    MANY_AGENTS
  );
  const took = await page.evaluate(() => {
    const timing = window as Window & { threadsChooser?: { drawn?: number; pressed?: number } };
    const read = timing.threadsChooser;
    return read?.drawn === undefined || read.pressed === undefined
      ? Number.POSITIVE_INFINITY
      : read.drawn - read.pressed;
  });
  console.log(
    `New thread's list drew ${MANY_AGENTS} agents ${Math.round(took)} ms after the press`
  );
  expect(took, "New thread's list draws every agent within 1 s of the press").toBeLessThan(
    CHOOSER_OPENS_WITHIN_MS
  );
  const last = registryName(MANY_AGENTS - 1);
  await chooserSearch(page).fill(last);
  await expect(
    chooserList(page).getByRole("option"),
    `typing "${last}" leaves one agent`
  ).toHaveCount(1);
  await expect(
    chooserList(page).getByRole("option").first(),
    `typing "${last}" finds it`
  ).toHaveAccessibleName(new RegExp(`^${last}(,|$)`));
});

/** The rows of c-built (plan lines 110-117), each on the largest issue. */

// SLOW(>=2s): it writes 880 threads, then searches them at 1440 and 390 px.
test("c-built: the list's search narrows the list to the threads whose words hold it", async ({
  browser,
  context,
  page,
}) => {
  test.setTimeout(LARGEST_ROW_MS);
  const seed: LargestIssue = await seedLargestIssue();
  const listPath = `/issues/${seed.key}/threads`;
  const hits = searchHits(seed.threads, SEARCH_WORD);
  const opened = await threadsPageAt({ browser, context, page }, test.info(), 1440);
  const on = opened.page;
  const reads: string[] = [];
  on.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() === "GET" && url.pathname.startsWith("/api/"))
      reads.push(`${url.pathname}${url.search}`);
  });
  /** Whether each of the three thread pages was read with `query`. */
  const pagesRead = (query: Record<string, string>) =>
    ["comments", "messages", "asks"].map((route) =>
      reads.some((read) => {
        const [path = "", search = ""] = read.split("?");
        const params = new URLSearchParams(search);
        return (
          path === `/api/v1/issues/${seed.key}/${route}` &&
          Object.entries(query).every(([name, value]) => params.get(name) === value)
        );
      })
    );
  try {
    await gotoThreads(on, allList(seed.key));
    await expect(
      control(threadsBar(on), CONTROL.searchBox),
      "the bar's search is the shared SearchBox"
    ).toHaveCount(1);
    await expectCount(on, LARGEST_THREADS, "All before a search");

    // A typed word leaves the threads whose words hold it, read through `q` on the three pages.
    await searchBox(on).fill(SEARCH_WORD);
    await expectCount(on, hits.size, `the search "${SEARCH_WORD}"`);
    await expectAddress(on, listPath, { choice: "all", q: SEARCH_WORD });
    expect(pagesRead({ q: SEARCH_WORD }), "the three thread pages read with q").toEqual([
      true,
      true,
      true,
    ]);
    expect(new Set(await everyPageIds(on, "the search's pages")), "the search's rows").toEqual(
      hits
    );

    // A reload, a row and Back to the list, the browser's Back, and the copied address keep it.
    await on.reload();
    await expect(searchBox(on), "after a reload the box holds the words").toHaveValue(SEARCH_WORD);
    await expectCount(on, hits.size, "after a reload");
    await openFirstRowAndBack(on);
    await expectAddress(on, listPath, { choice: "all", q: SEARCH_WORD });
    await expect(searchBox(on), "after Back to the list the box holds the words").toHaveValue(
      SEARCH_WORD
    );
    await openFirstRowAndGoBack(on);
    await expectAddress(on, listPath, { choice: "all", q: SEARCH_WORD });
    await expectCount(on, hits.size, "after Back");
    const copied = await openCopied(on);
    await expect(searchBox(copied), "the copied address's box holds the words").toHaveValue(
      SEARCH_WORD
    );
    await expectCount(copied, hits.size, "the copied address");
    await copied.close();

    // Typing and clearing leave the choice, the filters and the sort in the address.
    const kept = { choice: "all", kind: "note", order: "oldest", sort: "started" } as const;
    const notes = idsOf(seed.threads, (thread) => thread.kind === "note");
    await gotoThreads(on, threadsPath(seed.key, undefined, kept));
    await searchBox(on).fill(SEARCH_WORD);
    await expectAddress(on, listPath, { ...kept, q: SEARCH_WORD });
    await expectCount(on, [...hits].filter((id) => notes.has(id)).length, "the search among notes");
    await searchBox(on).fill("");
    await expectAddress(on, listPath, kept);
    await expectCount(on, notes.size, "the notes once the search is cleared");

    // A word no thread holds: the empty line's Clear search takes `q` alone out of the address.
    await gotoThreads(on, allList(seed.key));
    await searchBox(on).fill(NO_MATCH_WORD);
    await expect(
      threadsEmpty(on).getByText(noMatchLine(NO_MATCH_WORD)),
      "the search's empty line"
    ).toBeVisible();
    await threadsEmpty(on).getByRole("button", { exact: true, name: CLEAR_SEARCH }).click();
    await expectAddress(on, listPath, { choice: "all" });
    await on.reload();
    await expectCount(on, LARGEST_THREADS, "every page after Clear search and a reload");

    // Under Waiting on me, the search keeps Waiting on me's rows that hold the words, read from
    // Mine's pages with `q`.
    const waitingHits = [...seed.waiting].filter((id) => hits.has(id));
    await gotoThreads(on, threadsPath(seed.key, undefined, { choice: "waiting" }));
    await searchBox(on).fill(SEARCH_WORD);
    await expectCount(on, waitingHits.length, "the search under Waiting on me");
    await expectRowsAmong(on, new Set(waitingHits), "the search under Waiting on me");
    expect(pagesRead({ author: READER, q: SEARCH_WORD }), "Mine's pages read with q").toEqual([
      true,
      true,
      true,
    ]);
    await on.reload();
    await expect(searchBox(on), "after a reload the box holds the words").toHaveValue(SEARCH_WORD);
    await expectCount(on, waitingHits.length, "the search under Waiting on me after a reload");

    // At 390 px, Close search takes `q` alone out of the address.
    await on.setViewportSize(sizeAt(390));
    await gotoThreads(on, allList(seed.key, { q: SEARCH_WORD }));
    await expect(searchBox(on), "a phone's list opens with the search box open").toHaveValue(
      SEARCH_WORD
    );
    await threadsView(on).getByRole("button", { exact: true, name: CLOSE_SEARCH }).click();
    await expectAddress(on, listPath, { choice: "all" });
    await on.reload();
    await expectCount(on, LARGEST_THREADS, "every page after Close search and a reload");
  } finally {
    await opened.close();
  }
});

/** The four sorts of View's menu (`SF-9`), and the address each writes. */
const SORTS = [
  { by: "activity", order: "newest", query: {} },
  { by: "activity", order: "oldest", query: { order: "oldest" } },
  { by: "started", order: "newest", query: { sort: "started" } },
  { by: "started", order: "oldest", query: { order: "oldest", sort: "started" } },
] as const;

// SLOW(>=2s): it writes 880 threads, then reads them in each of the four sorts.
test("c-built: the list's sort reorders the list", async ({ browser, context, page }) => {
  test.setTimeout(LARGEST_ROW_MS);
  const seed = await seedLargestIssue();
  const listPath = `/issues/${seed.key}/threads`;
  const opened = await threadsPageAt({ browser, context, page }, test.info(), 1440);
  const on = opened.page;
  try {
    for (const sort of SORTS) {
      await gotoThreads(on, allList(seed.key));
      await expectRows(on, "All");
      await pickSort(on, sort.by, sort.order);
      const first = sortThreads(seed.threads, sort.by, sort.order)
        .slice(0, PAGE_ROWS)
        .map((thread) => thread.id);
      expect(
        await drawnRowIds(on),
        `${SORT_BY[sort.by]}, ${SORT_ORDER[sort.order]}: the first page`
      ).toEqual(first);
      await expectAddress(on, listPath, { choice: "all", ...sort.query });
    }

    // The last sort, Started and Oldest first, holds after a reload, a row and Back to the list,
    // the browser's Back and in the copied address, and View's menu marks it.
    const last = SORTS[3];
    const first = sortThreads(seed.threads, last.by, last.order)
      .slice(0, PAGE_ROWS)
      .map((thread) => thread.id);
    await on.reload();
    expect(await drawnRowIds(on), "the sort after a reload").toEqual(first);
    const menu = await openDisplayMenu(on, VIEW, threadsView(on));
    await expectChosen(menu, SORT_BY.section, SORT_BY.started);
    await expectChosen(menu, SORT_ORDER.section, SORT_ORDER.oldest);
    await control(threadsBar(on), CONTROL.displayMenu).click();
    await openFirstRowAndBack(on);
    await expectAddress(on, listPath, { choice: "all", ...last.query });
    expect(await drawnRowIds(on), "the sort after Back to the list").toEqual(first);
    await openFirstRowAndGoBack(on);
    expect(await drawnRowIds(on), "the sort after Back").toEqual(first);
    const copied = await openCopied(on);
    expect(await drawnRowIds(copied), "the sort in the copied address").toEqual(first);
    const copiedMenu = await openDisplayMenu(copied, VIEW, threadsView(copied));
    await expectChosen(copiedMenu, SORT_BY.section, SORT_BY.started);
    await expectChosen(copiedMenu, SORT_ORDER.section, SORT_ORDER.oldest);
    await copied.close();

    // A change of sort leaves the choice, the search and the filters in the address.
    const kept = { choice: "all", kind: "note", q: SEARCH_WORD } as const;
    await gotoThreads(on, threadsPath(seed.key, undefined, kept));
    await expectRows(on, "the searched notes");
    await pickSort(on, "started", "newest");
    await expectAddress(on, listPath, { ...kept, sort: "started" });
    const hits = searchHits(seed.threads, SEARCH_WORD);
    expect(await drawnRowIds(on), "the searched notes by Started").toEqual(
      sortThreads(
        seed.threads.filter((thread) => thread.kind === "note" && hits.has(thread.id)),
        "started",
        "newest"
      )
        .slice(0, PAGE_ROWS)
        .map((thread) => thread.id)
    );
  } finally {
    await opened.close();
  }
});

/** The kinds as the address writes them (`threads-route.test.ts`). */
const KIND_ADDRESS: Readonly<Record<ThreadKind, string>> = {
  approval: "approval",
  comment: "comment",
  decision: "decision",
  message: "message",
  note: "note",
  question: "question",
  text: "text",
};

/** The states as the address writes them. */
const STATE_ADDRESS: Readonly<Record<AskStateFilter, string>> = {
  answered: "answered",
  closed: "closed",
  open: "open",
};

// SLOW(>=2s): it writes 880 threads, then narrows them by each field of Filter at three widths.
test("c-built: the list's filter narrows the list", async ({ browser, context, page }) => {
  test.setTimeout(LARGEST_ROW_MS);
  const seed = await seedLargestIssue();
  const listPath = `/issues/${seed.key}/threads`;
  const opened = await threadsPageAt({ browser, context, page }, test.info(), 1440);
  const on = opened.page;
  try {
    // The panel holds Kind, State and With, and no Unread.
    await gotoThreads(on, allList(seed.key));
    const panel = await openFilterPanel(on, threadsView(on));
    for (const field of ["Kind", "State", "With"]) {
      await expect(
        panel.getByRole("button", { name: new RegExp(`^${field}( |$)`) }),
        `Filter holds ${field}`
      ).toHaveCount(1);
    }
    await expect(
      panel.getByRole("button", { name: /^Unread( |$)/ }),
      "Filter holds no Unread"
    ).toHaveCount(0);
    await shutFilterPanel(on);

    // Each kind alone, with its count, its chip and Filter's count.
    for (const [kind, word] of Object.entries(KIND_FILTER_WORDS) as [ThreadKind, string][]) {
      const kept = idsOf(seed.threads, (thread) => thread.kind === kind);
      await gotoThreads(on, allList(seed.key));
      await pickFilter(on, "Kind", [word]);
      await shutFilterPanel(on);
      await expectCount(on, kept.size, `Kind: ${word}`);
      await expectRowsAmong(on, kept, `Kind: ${word}`);
      await expect(filterChip(on, `Kind: ${word}`), `the chip of Kind: ${word}`).toBeVisible();
      await expect(filterTrigger(on), "Filter counts one field").toHaveAccessibleName(
        `${FILTER} · 1`
      );
      await expectAddress(on, listPath, { choice: "all", kind: KIND_ADDRESS[kind] });
    }

    // Two kinds are one chip in the shared form; its press brings the rows back.
    const questionsAndDecisions = idsOf(
      seed.threads,
      (thread) => thread.kind === "question" || thread.kind === "decision"
    );
    await gotoThreads(on, allList(seed.key));
    await pickFilter(on, "Kind", [KIND_FILTER_WORDS.question, KIND_FILTER_WORDS.decision]);
    await shutFilterPanel(on);
    await expectCount(on, questionsAndDecisions.size, "Kind: Question, Decision");
    const chip = filterChip(on, "Kind: Question, Decision");
    await expect(chip, "one chip names the field and its values").toBeVisible();
    await chip.click();
    await expectCount(on, LARGEST_THREADS, "the rows after the chip's press");
    await expectAddress(on, listPath, { choice: "all" });

    // Each state alone, on the asks alone.
    for (const [state, word] of Object.entries(STATE_FILTER_WORDS) as [AskStateFilter, string][]) {
      const kept = idsOf(seed.threads, (thread) => thread.state === state);
      await gotoThreads(on, allList(seed.key));
      await pickFilter(on, "State", [word]);
      await shutFilterPanel(on);
      await expectCount(on, kept.size, `State: ${word}`);
      await expectRowsAmong(on, kept, `State: ${word}`);
      await expect(
        filterChip(on, `State: ${word}, asks only`),
        `the chip of State: ${word}`
      ).toBeVisible();
      await expectAddress(on, listPath, { choice: "all", state: STATE_ADDRESS[state] });
    }

    // With one person.
    const withOther = idsOf(seed.threads, (thread) => thread.authors.includes(OTHER));
    await gotoThreads(on, allList(seed.key));
    await pickFilter(on, "With", [OTHER]);
    await shutFilterPanel(on);
    await expectCount(on, withOther.size, `With: ${OTHER}`);
    await expectRowsAmong(on, withOther, `With: ${OTHER}`);
    await expectAddress(on, listPath, { choice: "all", with: OTHER });

    // The × beside Filter clears every field.
    await gotoThreads(on, allList(seed.key));
    await pickFilter(on, "Kind", [KIND_FILTER_WORDS.question]);
    await pickFilter(on, "State", [STATE_FILTER_WORDS.open]);
    await shutFilterPanel(on);
    await expect(filterTrigger(on), "Filter counts two fields").toHaveAccessibleName(
      `${FILTER} · 2`
    );
    await clearFiltersButton(on).click();
    await expectCount(on, LARGEST_THREADS, "every row after Clear filters");
    await expectAddress(on, listPath, { choice: "all" });

    // A reload, a row and Back to the list, the browser's Back and the copied address keep them,
    // and Filter's count, the field's value, the chip and the count line show them.
    const questions = idsOf(seed.threads, (thread) => thread.kind === "question");
    await gotoThreads(on, allList(seed.key, { kind: "question" }));
    await on.reload();
    await expectCount(on, questions.size, "Kind: Question after a reload");
    await expect(filterChip(on, "Kind: Question"), "the chip after a reload").toBeVisible();
    await expect(filterTrigger(on), "Filter's count after a reload").toHaveAccessibleName(
      `${FILTER} · 1`
    );
    const reloaded = await openFilterPanel(on, threadsView(on));
    const kindTrigger = reloaded.getByRole("button", { name: /^Kind( |$)/ });
    await kindTrigger.click();
    await expect(
      on.getByRole("option", { name: /^Question(,|$)/ }),
      "Kind's list marks Question after a reload"
    ).toHaveAttribute("aria-selected", "true");
    await on.keyboard.press("Escape");
    await shutFilterPanel(on);
    await openFirstRowAndBack(on);
    await expectAddress(on, listPath, { choice: "all", kind: "question" });
    await openFirstRowAndGoBack(on);
    await expectCount(on, questions.size, "Kind: Question after Back");
    const copied = await openCopied(on);
    await expectCount(copied, questions.size, "Kind: Question in the copied address");
    await expect(
      filterChip(copied, "Kind: Question"),
      "the chip in the copied address"
    ).toBeVisible();
    await copied.close();

    // A field's change, a chip's press and the × change the filters alone.
    const kept = { choice: "all", q: SEARCH_WORD, sort: "started" } as const;
    await gotoThreads(on, threadsPath(seed.key, undefined, kept));
    await pickFilter(on, "Kind", [KIND_FILTER_WORDS.note]);
    await shutFilterPanel(on);
    await expectAddress(on, listPath, { ...kept, kind: "note" });
    await filterChip(on, "Kind: Note").click();
    await expectAddress(on, listPath, kept);
    await pickFilter(on, "Kind", [KIND_FILTER_WORDS.note]);
    await shutFilterPanel(on);
    await clearFiltersButton(on).click();
    await expectAddress(on, listPath, kept);

    // Filters that leave no row: the empty line's own Clear filters, in the bar's wide, narrow and
    // phone forms, takes the filters alone out of the address.
    for (const width of [1440, 1024, 390]) {
      await on.setViewportSize(sizeAt(width));
      await gotoThreads(on, allList(seed.key, { kind: "decision", state: "closed" }));
      await expect(
        threadsEmpty(on).getByText(NO_FILTER_MATCH),
        `at ${width} px: the filters' empty line`
      ).toBeVisible();
      await threadsEmpty(on).getByRole("button", { exact: true, name: CLEAR_FILTERS }).click();
      await expectAddress(on, listPath, { choice: "all" });
      await on.reload();
      await expectCount(
        on,
        LARGEST_THREADS,
        `at ${width} px: every row after Clear filters and a reload`
      );
    }
  } finally {
    await opened.close();
  }
});

// SLOW(>=2s): it writes 880 threads, then reads four threads in Threads and one in the Inbox.
test("c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox", async ({
  browser,
  context,
  page,
}) => {
  test.setTimeout(LARGEST_ROW_MS);
  const seed = await seedLargestIssue();
  const opened = await threadsPageAt({ browser, context, page }, test.info(), 1440);
  const on = opened.page;
  /** The three replies and the box of the opened record, in the order they stand. */
  const repliesAndBox = async () =>
    verticalOrder({
      box: recordTextboxes(on),
      ...Object.fromEntries(
        ORDER_REPLIES.map((words, index) => [
          `reply ${index + 1}`,
          openedRecord(on).getByText(words).first(),
        ])
      ),
    });
  try {
    await gotoThreads(on, threadsPath(seed.key, seed.order.post, { choice: "all" }));
    await expect(openedRecord(on), "the reader's post opens").toBeVisible();
    expect(await repliesAndBox(), "Oldest first").toEqual(["reply 1", "reply 2", "reply 3", "box"]);
    await threadOrderControl(on).click();
    await expect(threadOrderControl(on), "the control reads Newest first").toHaveAccessibleName(
      `Thread order: ${SORT_ORDER.newest}`
    );
    expect(await repliesAndBox(), "Newest first, the box beside the newest").toEqual([
      "box",
      "reply 3",
      "reply 2",
      "reply 1",
    ]);
    await on.reload();
    await expect(openedRecord(on), "the post after a reload").toBeVisible();
    expect(await repliesAndBox(), "Newest first after a reload").toEqual([
      "box",
      "reply 3",
      "reply 2",
      "reply 1",
    ]);

    // The Inbox's reading pane of the same thread, and its View menu.
    await on.goto("/");
    const pane = await openInPane(on, replyRowId(seed.order.post));
    expect(
      await verticalOrder(
        Object.fromEntries(
          ORDER_REPLIES.map((words, index) => [`reply ${index + 1}`, pane.getByText(words)])
        )
      ),
      "the Inbox's pane draws Newest first"
    ).toEqual(["reply 3", "reply 2", "reply 1"]);
    const menu = await openDisplayMenu(on);
    await expectChosen(menu, THREAD_ORDER_SECTION, SORT_ORDER.newest);

    // Three other records, with no press on their controls.
    for (const [what, id] of [
      ["a comment thread", seed.order.comment],
      ["a message thread", seed.order.message],
      ["an ask", seed.order.ask],
    ] as const) {
      await gotoThreads(on, threadsPath(seed.key, id, { choice: "all" }));
      await expect(openedRecord(on), `${what} opens`).toBeVisible();
      expect(
        await verticalOrder(
          Object.fromEntries(
            ORDER_REPLIES.map((words, index) => [
              `reply ${index + 1}`,
              openedRecord(on).getByText(words),
            ])
          )
        ),
        `${what} draws Newest first`
      ).toEqual(["reply 3", "reply 2", "reply 1"]);
    }
  } finally {
    await opened.close();
  }
});

// SLOW(>=2s): it writes 880 threads, then reads the width rule at each width of R1.
test("c-built: at each width of R1 Threads' column takes the whole width the shell gives it", async ({
  browser,
  context,
  page,
}) => {
  test.setTimeout(LARGEST_ROW_MS);
  const seed = await seedLargestIssue();
  for (const { width } of R1_SIZES) {
    await test.step(`${width} px`, async () => {
      const opened = await threadsPageAt(
        { browser, context, page },
        test.info(),
        width,
        projectTouch()
      );
      try {
        await expectThreadsFill(opened.page, seed.key, seed.longNote, width);
      } finally {
        await opened.close();
      }
    });
  }
});

// SLOW(>=2s): it writes 880 threads, then starts a thread with an agent and reads its reply.
test("c-built: New thread chooses an agent and sends to it", async ({ browser, context, page }) => {
  test.setTimeout(LARGEST_ROW_MS);
  const seed = await seedLargestIssue();
  await seedChooserAgents();
  const opened = await threadsPageAt({ browser, context, page }, test.info(), 1440);
  const on = opened.page;
  try {
    await gotoThreads(on, allList(seed.key));
    await newThreadButton(on).click();
    await expect(newThreadPanel(on), "New thread opens").toBeVisible();
    await expect(chooserSearch(on), "the caret stands in the chooser's search").toBeFocused();

    // Enter on an option picks it.
    await chooserSearch(on).fill(CHOOSER_AGENTS.checker.name);
    await on.keyboard.press("ArrowDown");
    await on.keyboard.press("Enter");
    await expect(chooserList(on), "Enter picks and shuts the list").toHaveCount(0);
    await expect(
      chooserTrigger(on),
      "the trigger names the agent Enter picked"
    ).toHaveAccessibleName(new RegExp(literal(CHOOSER_AGENTS.checker.name)));
    await expect(
      newThreadPanel(on).getByText(toAgent(CHOOSER_AGENTS.checker.name)),
      "the box names it"
    ).toBeVisible();

    // A press on an option picks it.
    await chooseAgent(on, CHOOSER_AGENTS.builder.name);
    await expect(
      chooserTrigger(on),
      "the trigger names the agent the press picked"
    ).toHaveAccessibleName(new RegExp(literal(CHOOSER_AGENTS.builder.name)));
    await expect(
      newThreadPanel(on).getByText(toAgent(CHOOSER_AGENTS.builder.name)),
      "the box names it"
    ).toBeVisible();

    // Send writes a root message to that agent, and the agent's reply comes back in its thread.
    const words = "Start the copies after the checks.";
    await newThreadPanel(on).getByRole("textbox", { exact: true, name: MESSAGE }).fill(words);
    await newThreadPanel(on).getByRole("button", { exact: true, name: SEND }).click();
    await expect(on, "Send opens the new thread").toHaveURL(
      new RegExp(`/issues/${seed.key}/threads/[0-9a-f-]{36}`)
    );
    const id = new URL(on.url()).pathname.split("/").at(-1) ?? "";
    const read = await readMessage(id);
    expect(read.message.target, "the message's target is the chosen agent").toBe(
      `session:${CHOOSER_AGENTS.builder.id}`
    );
    expect(read.message.body, "the message holds the words").toBe(words);
    await replyToMessageDelivery(
      id,
      { attempt: 1, body: "Started." },
      { id: CHOOSER_AGENTS.builder.id, kind: "session" }
    );
    await expect(
      openedRecord(on).getByText("Started."),
      "the agent's reply comes back in the thread"
    ).toBeVisible();
  } finally {
    await opened.close();
  }
});

/**
 * The ten rows "the design: …" (plan lines 93-103) and the state table's rows (plan lines
 * 138-160), which the next slice of dispatch://INFRA-6935 writes in this block, on the helpers and
 * the seeds of `e2e/threads-design.ts` and titled as the plan words them, so `threads-faults.ts`
 * finds each by its title.
 */
test.describe("the design and its states", () => {
  // The next slice's rows stand here.
});
