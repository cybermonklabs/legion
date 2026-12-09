/** @stack real
 *  Threads' rows read what the server stores and counts: 880 threads written through its routes,
 *  the pages, searches, filters and sorts its thread routes answer, the reads a cold load sends,
 *  each kind of thread's record and the agents' registry, which a recording would freeze. */

import { randomUUID } from "node:crypto";
import type { Browser, BrowserContext, Locator, Page } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { CONTROL_LABELS, DECLARED_WORDS, wordsIn } from "../web/src/features/issue-page/page-words";
import { userPreferenceStorageKey } from "../web/src/features/shell/userPreference";
import { earlierRepliesLabel } from "../web/src/features/threads/thread-layout";
import { pollAgentListEvery } from "./agents";
import { createComment, createMessage, replyToMessageDelivery } from "./api";
import { literal } from "./dashboard-support";
import { expectTimeout } from "./expect-timeout";
import { control, listOf, listTrigger, openDisplayMenu, openFilterPanel } from "./filters";
import { nextFrames, settledScrollTop } from "./frames";
import { replyRowId } from "./inbox-threads";
import { gotoIssue } from "./issue-page";
import { composer, wordsInField } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { earlierReplies, recordBox, threadsCount } from "./issue-page-threads";
import { answerTo } from "./keyed-writes";
import { watchLiveSockets } from "./live-socket-watch";
import { pauseClock } from "./page-clock";
import { settledState, settledValue } from "./settled";
import { expect, test } from "./test";
import { auditThreads, findingLines } from "./threads-audit";
import {
  ADDRESS,
  type AddressQuery,
  AGE_COLUMN_FROM,
  APPROVAL_STATE_WORDS,
  type AskStateFilter,
  anyChoicePart,
  BACK_TO_LIST,
  BOUNDARY_WIDTHS,
  BOX_FIELD_HEIGHT,
  barForm,
  boxOf,
  CHOICES,
  CHOOSE_AN_AGENT,
  CHOOSER,
  CHOOSER_AGENTS,
  CHOSEN_MARK,
  type Choice,
  type ChooserOptionReading,
  CLEAR_FILTERS,
  CLEAR_SEARCH,
  CLOSE_SEARCH,
  CLOSED_STATE_WORDS,
  CONTROL_HEIGHT,
  choicePart,
  choiceSwitch,
  chooseAgent,
  chooserForm,
  chooserList,
  chooserOption,
  chooserOptionId,
  chooserOptionName,
  chooserOptions,
  chooserSearch,
  chooserTrigger,
  clearFiltersButton,
  coldLoad,
  composeDialog,
  cutFault,
  DESIGN_LINES,
  type DesignIssue,
  DOCKET_NAME,
  drawnRowIds,
  everyPageIds,
  expectAddress,
  expectCount,
  expectPointer,
  expectRows,
  expectThreadsFill,
  type Fault,
  FILTER,
  failLoginRead,
  filterTrigger,
  foldControl,
  footBox,
  footSend,
  gateRequests,
  gotoThreads,
  HEAD_KIND_LINE,
  headKind,
  headState,
  installFaults,
  issueColumn,
  KIND_FILTER_WORDS,
  KIND_LINE,
  KIND_WORDS,
  KINDS,
  LARGEST_THREADS,
  type LargestIssue,
  LIST_DEFAULT,
  LIST_FLOOR,
  LONG_THREAD_ENTRIES,
  linesOf,
  listedSessions,
  MANY_AGENTS,
  MESSAGE,
  NAMED_INDENT,
  NEW_THREAD,
  NEXT_PAGE,
  NEXT_THREAD,
  NO_FILTER_MATCH,
  NO_MATCH_WORD,
  NOTE_WRITERS,
  newMessageButton,
  newThreadButton,
  newThreadPanel,
  noAgentMatch,
  noMatchLine,
  OPEN_IN_DOCUMENT,
  ORDER_REPLIES,
  OTHER,
  openedRecord,
  openFilterChip,
  openInboxViewRow,
  openPhoneOptions,
  openSearch,
  PAGE_READS,
  PAGE_ROWS,
  PAGER_COUNT,
  type PickerAgent,
  type PickerAgents,
  PLANNER,
  PREVIOUS_PAGE,
  PREVIOUS_THREAD,
  phoneBar,
  phoneChoice,
  phoneControl,
  phoneOptions,
  pickFilter,
  pickSort,
  postMode,
  pressChoice,
  R1_SIZES,
  READER,
  RECIPIENTS,
  RECORD_FLOOR,
  RECORD_READS,
  REFERENCED_TITLE,
  REPLY,
  RETRY,
  REVIEWER,
  type RecordState,
  type RowReading,
  readEntries,
  readLog,
  readMessage,
  readRecordFrame,
  readRows,
  readStateFrame,
  readWidths,
  recipientsList,
  recipientsSearch,
  recordColumn,
  recordEntries,
  recordEntry,
  recordHead,
  recordQuote,
  recordStateFrame,
  recordTextboxes,
  referenceRunLines,
  refuseFirst,
  registryName,
  relistPickerAgents,
  SEARCH_THREADS,
  SEARCH_WORD,
  SEND,
  type SeededThread,
  SHOW_FEWER,
  SORT_BY,
  SORT_ORDER,
  STATE_FILTER_WORDS,
  STATE_LINES,
  STATE_WORDS,
  searchBox,
  searchHits,
  seedChooserAgents,
  seedDesignIssue,
  seedEmptyIssue,
  seedGoneAndChanged,
  seedKind,
  seedLargestIssue,
  seedManyAgents,
  seedOldMessageAddress,
  seedPickerAgents,
  seedStateIssue,
  seedViews,
  seedWidthIssue,
  showView,
  shutChooser,
  shutFilterPanel,
  sizeAt,
  sortThreads,
  stripControl,
  TEXT_CHANGED,
  THREAD_OPTIONS,
  THREAD_ORDER_SECTION,
  THREADS_VIEWS,
  type ThreadKind,
  threadJump,
  threadOrderControl,
  threadRow,
  threadRows,
  threadSource,
  threadsBar,
  threadsDivider,
  threadsEmpty,
  threadsList,
  threadsPageAt,
  threadsPager,
  threadsPath,
  threadsView,
  toAgent,
  UNREAD_DOT,
  URGENCY_WORDS,
  VIEW,
  VIEW_ORIGINAL_TEXT,
  VIEW_PICTURES,
  type ViewsSeed,
  viewWords,
  WHOLE_QUOTE,
  watchReadMarks,
  writeMessage,
} from "./threads-design";
import { openInPane, verticalOrder } from "./threads-order";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

/**
 * Threads' reviewed design (dispatch://INFRA-6935), read on the real stack: the inventory rows of
 * plan v21's "The tests named before code" (lines 88-117), each titled as the plan words it, the
 * six rows of c-built, each on the largest issue of R1 at its real thread count
 * (`seedLargestIssue`), and between the reply-order row and the width row the c-built row of F004
 * on the state table's issue (`seedStateIssue`), in the block "the design and its states" the ten
 * rows "the design: …", the state table's rows and the `PaneDivider` case (plan lines 93-103,
 * 138-163), and at the end the five rows of c-picker (plan v26, "The rows of c-picker"), each on
 * the issue of `seedPickerAgents`. The row "every fault of R1 has its row" needs no browser and
 * stands in `e2e/__tests__/threads-faults.test.ts`.
 *
 * The rows are written before the view and read it only through the contract
 * `e2e/threads-design.ts` states in its head comment. The rows of c-built and every file they
 * import load at `main`, so the tester runs them there (the plan's "Testing"): they import only the
 * harness, existing e2e helpers, `threads-design.ts`, `threads-audit.ts` and `web/src` modules that
 * exist on `main`, and every word they read is a literal of the content decision.
 *
 * A row with a case for each width is a `describe` of the row's title holding one test a case, so
 * a run shows case by case which held; a row whose seed is the largest issue reads its cases as
 * steps of one test with soft assertions, so the seed is written once (`atEachWidth`, which
 * records a width's failure and reads the next width).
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

/** The ids of the `threads` that `keep` keeps. */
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
              // A 16 px chevron has a 23 px bounding box halfway through its rotation.
              // Read the resting layout, not a frame of the shared control's transition.
              await opened.page.evaluate(async () => {
                await Promise.allSettled(
                  document
                    .getAnimations()
                    .filter((animation) => animation instanceof CSSTransition)
                    .map((animation) => animation.finished)
                );
              });
              const found = findingLines(await auditThreads(opened.page, { coarse }));
              expect.soft(found, `${view.name} at ${width} px: off the design's scale`).toEqual([]);
              if (width >= 2560 && ["pictures-1098", "pictures-1098-run12"].includes(view.name)) {
                await expectSplitHeadPinned(opened.page, `${view.name} at ${width} px`);
              }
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
    `cold list: Threads' own ${list.own.requests} requests, ${list.own.jsonBytes} bytes of JSON, by route ${JSON.stringify(list.own.byRoute)}; uncounted ${JSON.stringify(list.others)}`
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
    `cold thread: Threads' own ${record.own.requests} requests, ${record.own.jsonBytes} bytes of JSON, by route ${JSON.stringify(record.own.byRoute)}; uncounted ${JSON.stringify(record.others)}`
  );
  const waiting = await coldLoad(browser, threadsPath(seed.key), async (page) => {
    const form = await barForm(page);
    await expectChoiceOn(page, form, "waiting", "the implicit cold Waiting list");
    await expectCount(page, seed.waiting.size, "the cold Waiting list");
    await expectRowsAmong(page, seed.waiting, "the cold Waiting list");
    await expect(threadRows(page), "Waiting draws only its current page").toHaveCount(
      Math.min(PAGE_ROWS, seed.waiting.size)
    );
  });
  console.log(
    `cold waiting: Threads' own ${waiting.own.requests} requests, ${waiting.own.jsonBytes} bytes of JSON, by route ${JSON.stringify(waiting.own.byRoute)}; uncounted ${JSON.stringify(waiting.others)}`
  );
  expect
    .soft(waiting.own.requests, "Waiting's cold request bound")
    .toBeLessThanOrEqual(COLD_LOAD_REQUESTS);
  expect
    .soft(waiting.own.jsonBytes, "Waiting's cold JSON bound")
    .toBeLessThanOrEqual(COLD_LOAD_JSON_BYTES);
  expect
    .soft(waiting.perThread.length, "Waiting hydrates at most its current page")
    .toBeLessThanOrEqual(PAGE_ROWS);
  expect
    .soft(new Set(waiting.perThread).size, "Waiting reads each selected identity once")
    .toBe(waiting.perThread.length);
  for (const path of waiting.perThread) {
    const query = new URL(path, "http://threads.test").searchParams;
    expect.soft(query.get("replies_limit"), "Waiting bounds each reply-body read").toBe("5");
    expect.soft(query.has("replies_before"), "Waiting never walks earlier pages").toBe(false);
  }
  // R40's bound counts Threads' own reads as INFRA-5704's R15 lists them; every other read of the
  // page is printed above with its bytes and not counted (part N's, decision 465 (3);
  // dispatch://INFRA-6935/comment/bd3980fa-e207-442a-8c3a-843b42881dbf).
  for (const [what, cost] of [
    ["the list", list.own],
    ["the thread", record.own],
  ] as const) {
    expect
      .soft(cost.requests, `${what}'s cold load: Threads' own requests under /api/`)
      .toBeLessThanOrEqual(COLD_LOAD_REQUESTS);
    expect
      .soft(cost.jsonBytes, `${what}'s cold load: bytes of JSON of Threads' own reads`)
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
  await onPageAt({ browser, context, page }, 1440, async (on) => {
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
  });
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
  await onPageAt({ browser, context, page }, 1440, async (on) => {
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
    await expectRows(on, "the sort after a reload");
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
    await expectRows(copied, "the sort in the copied address");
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
  });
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
  await onPageAt({ browser, context, page }, 1440, async (on) => {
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
      await expect(
        await openFilterChip(on, `Kind: ${word}`),
        `the chip of Kind: ${word}`
      ).toBeVisible();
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
    const chip = await openFilterChip(on, "Kind: Question, Decision");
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
        await openFilterChip(on, `State: ${word}, asks only`),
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
    await expect(
      await openFilterChip(on, "Kind: Question"),
      "the chip after a reload"
    ).toBeVisible();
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
      await openFilterChip(copied, "Kind: Question"),
      "the chip in the copied address"
    ).toBeVisible();
    await copied.close();

    // A field's change, a chip's press and the × change the filters alone.
    const kept = { choice: "all", q: SEARCH_WORD, sort: "started" } as const;
    await gotoThreads(on, threadsPath(seed.key, undefined, kept));
    await pickFilter(on, "Kind", [KIND_FILTER_WORDS.note]);
    await shutFilterPanel(on);
    await expectAddress(on, listPath, { ...kept, kind: "note" });
    await (await openFilterChip(on, "Kind: Note")).click();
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
      if (width === 1024) {
        const field = searchBox(on);
        await expect(
          field,
          "the filtered 1024 px bar keeps its search input visible"
        ).toBeVisible();
        await expect(field).toHaveValue("");
        await expect(field).toHaveAttribute("placeholder", SEARCH_THREADS);
        await expect(
          field,
          "the placeholder fits at rest, not only while focused"
        ).not.toBeFocused();
        await expect
          .poll(
            async () => {
              const metric = await wordsInField(field, SEARCH_THREADS);
              return metric.room - metric.width;
            },
            { message: "the complete placeholder fits the filtered 1024 px input, by canvas width" }
          )
          .toBeGreaterThanOrEqual(-0.5);
      }
      await threadsEmpty(on).getByRole("button", { exact: true, name: CLEAR_FILTERS }).click();
      await expectAddress(on, listPath, { choice: "all" });
      await on.reload();
      await expectCount(
        on,
        LARGEST_THREADS,
        `at ${width} px: every row after Clear filters and a reload`
      );
    }
  });
});

// SLOW(>=2s): it writes 880 threads, then reads four threads in Threads and one in the Inbox.
test("c-built: the reply-order control reverses the open thread, and the choice holds after a reload and in the Inbox", async ({
  browser,
  context,
  page,
}) => {
  test.setTimeout(LARGEST_ROW_MS);
  const seed = await seedLargestIssue();
  await onPageAt({ browser, context, page }, 1440, async (on) => {
    // The record marks the reader's post read once its newest reply has stood on screen for a
    // second (`useMarkThreadRead`), and the row reaches its reload at about that time, so the mark
    // landed before the reload in some runs and after it in others (CI run 48333776785, shard-4).
    // The row therefore waits for the mark. Each surface after it draws the post read, so U3
    // folds the oldest of its three replies, and the row opens that fold before it reads the
    // order. Before the reload the record folds none of the three replies it opened with unread,
    // even once the mark lands (its held fold, F004 of #7291), so the checks there open nothing.
    const marked = answerTo(on, "PUT", `/api/v1/me/threads/${seed.order.post}/read`);
    await gotoThreads(on, threadsPath(seed.key, seed.order.post, { choice: "all" }));
    await expect(openedRecord(on), "the reader's post opens").toBeVisible();
    expect(await replyOrder(on, recordTextboxes(on)), "Oldest first").toEqual([
      "reply 1",
      "reply 2",
      "reply 3",
      "box",
    ]);
    await threadOrderControl(on).click();
    await expect(threadOrderControl(on), "the control reads Newest first").toHaveAccessibleName(
      `Thread order: ${SORT_ORDER.newest}`
    );
    expect(
      await replyOrder(on, recordTextboxes(on)),
      "Newest first, the box beside the newest"
    ).toEqual(["box", "reply 3", "reply 2", "reply 1"]);
    expect((await marked).status(), "the post's read mark lands before the reload").toBe(204);
    await on.reload();
    await expect(openedRecord(on), "the post after a reload").toBeVisible();
    await expect(foldControl(on), "the reloaded post folds its oldest reply").toHaveAccessibleName(
      "Show 1 earlier reply"
    );
    await foldControl(on).click();
    expect(await replyOrder(on, recordTextboxes(on)), "Newest first after a reload").toEqual([
      "box",
      "reply 3",
      "reply 2",
      "reply 1",
    ]);

    // The Inbox's reading pane of the same thread, and its View menu.
    await on.goto("/");
    const pane = await openInPane(on, replyRowId(seed.order.post));
    const fold = pane.getByRole("button", { exact: true, name: "Show 1 earlier reply" });
    await expect(fold, "the Inbox's pane folds the read post's oldest reply").toBeVisible();
    await fold.click();
    expect(
      await verticalOrder(
        Object.fromEntries(
          ORDER_REPLIES.map((words, index) => [`reply ${index + 1}`, pane.getByText(words)])
        )
      ),
      "the Inbox's pane draws Newest first"
    ).toEqual(["reply 3", "reply 2", "reply 1"]);
    // The Inbox's View is a field list (`DisplayMenu`'s `layout="fields"`): Thread order is a row
    // under its heading "Threads" (`features/inbox/Inbox.tsx`, its `displayMenu`), whose choices
    // stand under it only once it is open, as INFRA-6758's own rows read it
    // (`inbox-filter-view.e2e.ts`).
    const menu = await openDisplayMenu(on);
    await openInboxViewRow(menu, THREAD_ORDER_SECTION);
    await expectChosen(menu, THREAD_ORDER_SECTION, SORT_ORDER.newest);

    // Three other records, with no press on their order controls. None of their replies is
    // unread: `seedLargestIssue` writes them before at least 232 more events (the later list's
    // 23 + 5 + 4 + 5 + 5 replies, 165 + 2 answers, 8 hand-ons, 6 declines, 5 retractions and 4
    // resolutions), so they stand outside the newest 200 events the marks read (LS-2). U3 then
    // folds all but the two newest, and the row opens the fold before it reads the order.
    for (const [what, id] of [
      ["a comment thread", seed.order.comment],
      ["a message thread", seed.order.message],
      ["an ask", seed.order.ask],
    ] as const) {
      await gotoThreads(on, threadsPath(seed.key, id, { choice: "all" }));
      await expect(openedRecord(on), `${what} opens`).toBeVisible();
      await expect(foldControl(on), `${what} folds its oldest reply`).toHaveAccessibleName(
        "Show 1 earlier reply"
      );
      await foldControl(on).click();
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
  });
});

/** The replies under the reader's post `ordered` in F004's row, oldest first: the three that
 *  `seedStateIssue` writes, then four the row writes as another person. All seven are unread, so
 *  U3 shows the newest five, from the oldest unread reply among them on, and folds the oldest
 *  `LATE_MARK_FOLDED`, each unread (`threadLayout`). */
const LATE_MARK_REPLIES: readonly string[] = [
  ...ORDER_REPLIES,
  ...[4, 5, 6, 7].map((place) => `Reply ${place}, written after the three, names its place.`),
];

/** How many of `LATE_MARK_REPLIES` the record folds at its open. */
const LATE_MARK_FOLDED = 2;

/** The path of a thread's read mark, which the record sends as a PUT (`useMarkThreadRead`). */
const READ_MARK = /^\/api\/v1\/me\/threads\/[^/]+\/read$/;

// SLOW(>=2s): it seeds the state table's issue, then waits for the read mark, 1 s after the draw.
test("c-built: a read mark that lands after the record draws folds nothing on screen", async ({
  browser,
  context,
  page,
}) => {
  const seed = await seedStateIssue();
  for (const body of LATE_MARK_REPLIES.slice(ORDER_REPLIES.length)) {
    await createComment(seed.key, { body, reply_to: seed.records.ordered }, { login: OTHER });
  }
  await onPageAt({ browser, context, page }, 1440, async (on) => {
    // The record's read mark is held until the record has drawn its five newest replies, each
    // unread, under a fold over the two oldest, so it lands after the draw, as it landed 1.3 s
    // after the draw in CI (F004 of #7291). The fold holds the replies it opened with until the
    // reader acts on it: a node is folded only when the reader folds it (root R6), so nothing
    // moves under the reader (INFRA-1196's architect,
    // dispatch://INFRA-6935/comment/f6c46cbf-cc0f-4d0d-a477-aae80161ac2b). Its count of unread
    // replies follows the read state, as the dots do (the architect,
    // dispatch://INFRA-6935/comment/16ddf47f-9795-4bc3-a2e8-17b379494488).
    const replies = LATE_MARK_REPLIES.map((words, index) => ({
      place: index + 1,
      reply: openedRecord(on).getByText(words),
    }));
    const folded = replies.slice(0, LATE_MARK_FOLDED);
    const shown = replies.slice(LATE_MARK_FOLDED);
    const dots = openedRecord(on).getByRole("img", { exact: true, name: UNREAD_DOT });
    const gate = await gateRequests(on, "PUT", READ_MARK);
    try {
      await gotoThreads(on, threadsPath(seed.key, seed.records.ordered, { choice: "all" }));
      for (const { place, reply } of shown) {
        await expect(reply, `reply ${place} is drawn`).toBeVisible();
      }
      await expect.poll(gate.held, { message: "the read mark is held" }).toBeGreaterThan(0);
      // Before the mark lands the record shows its five newest replies, each unread, and folds
      // the two oldest, each unread. Its row holds the newest five alone (S9), so the fold names
      // those two only once the record's own read holds all seven, and the checks that they are
      // folded follow the fold's name.
      await expect(dots, "the five shown replies are drawn unread").toHaveCount(shown.length);
      await expect(foldControl(on), "the fold holds two replies, both unread").toHaveAccessibleName(
        earlierRepliesLabel(LATE_MARK_FOLDED, LATE_MARK_FOLDED)
      );
      for (const { place, reply } of folded) {
        await expect(reply, `reply ${place} is folded before the mark`).toBeHidden();
      }

      // The mark lands, and the render it causes takes the replies' unread dots.
      const landed = on.waitForResponse(
        (response) =>
          response.request().method() === "PUT" && READ_MARK.test(new URL(response.url()).pathname)
      );
      gate.release();
      expect((await landed).status(), "the read mark lands").toBe(204);
    } finally {
      gate.release();
    }
    await expect(dots, "the read mark's render takes the replies' unread dots").toHaveCount(0);

    // That render moves no reply into the fold or out of it, and the fold's count of unread
    // replies agrees with the dots. Each check is soft, so a failure names every reply the mark
    // moved and the count the fold drew.
    for (const { place, reply } of shown) {
      await expect.soft(reply, `the read mark folded reply ${place} on screen`).toBeVisible();
    }
    for (const { place, reply } of folded) {
      await expect.soft(reply, `the read mark unfolded reply ${place}`).toBeHidden();
    }
    await expect
      .soft(foldControl(on), "the fold's count disagrees with the dots after the read mark")
      .toHaveAccessibleName(earlierRepliesLabel(LATE_MARK_FOLDED));
  });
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
  await onPageAt({ browser, context, page }, 1440, async (on) => {
    await gotoThreads(on, allList(seed.key));
    await newThreadButton(on).click();
    await expect(newThreadPanel(on), "New thread opens").toBeVisible();
    await expect(chooserSearch(on), "the caret stands in the chooser's filter").toBeFocused();

    // From the filter, the words leave one option, and ArrowDown and Enter choose it.
    await chooserSearch(on).fill(CHOOSER_AGENTS.checker.name);
    await on.keyboard.press("ArrowDown");
    await on.keyboard.press("Enter");
    await expect(chooserList(on), "Enter picks and shuts the list").toHaveCount(0);
    await expect(
      chooserTrigger(on),
      "the trigger names the agent Enter picked"
    ).toHaveAccessibleName(`${CHOOSER} ${CHOOSER_AGENTS.checker.name}`);
    await expect(
      newThreadPanel(on).getByText(toAgent(CHOOSER_AGENTS.checker.name)),
      "the box names it"
    ).toBeVisible();

    // A press on an option picks it.
    await chooseAgent(on, CHOOSER_AGENTS.builder.name);
    await expect(
      chooserTrigger(on),
      "the trigger names the agent the press picked"
    ).toHaveAccessibleName(`${CHOOSER} ${CHOOSER_AGENTS.builder.name}`);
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
  });
});

/** R1's widths, in the record's order (content section 15). */
const R1_WIDTHS: readonly number[] = R1_SIZES.map((size) => size.width);

/** The fixtures a row hands the helpers that open a page at a width. */
interface Fixtures {
  readonly browser: Browser;
  readonly context: BrowserContext;
  readonly page: Page;
}

/** Runs `check` at each of `widths`, each width a step of its own: a failure at one width is
 *  recorded and the next width is read, so a run shows width by width which held, as a row whose
 *  seed is the largest issue reads its cases. */
async function atEachWidth(
  widths: readonly number[],
  check: (width: number) => Promise<void>
): Promise<void> {
  for (const width of widths) {
    await test.step(`${width} px`, async () => {
      await check(width).then(
        () => undefined,
        (error: unknown) => {
          expect.soft(String(error), `${width} px`).toBe("");
        }
      );
    });
  }
}

/** The three `ORDER_REPLIES` of the opened record and `box`, in the order they stand on the page
 *  (`REC-7`). */
async function replyOrder(page: Page, box: Locator): Promise<string[]> {
  return verticalOrder({
    box,
    ...Object.fromEntries(
      ORDER_REPLIES.map((words, index) => [
        `reply ${index + 1}`,
        openedRecord(page).getByText(words).first(),
      ])
    ),
  });
}

/** Runs `check` on a page at `width`, signed in as the reader with the new page on and with a
 *  coarse pointer below 768 px as R1's phone has, and closes what it opened. */
async function onPageAt(
  fixtures: Fixtures,
  width: number,
  check: (on: Page) => Promise<void>
): Promise<void> {
  const opened = await threadsPageAt(fixtures, test.info(), width, width < 768);
  try {
    await check(opened.page);
  } finally {
    await opened.close();
  }
}

/** A page at `width` in a context of its own, so a clock it installs or a route it holds reaches
 *  no other step, signed in as the reader with the new page on. */
async function freshPage(
  browser: Browser,
  width: number
): Promise<{ readonly close: () => Promise<void>; readonly page: Page }> {
  const context = await asUser(browser, READER, {
    hasTouch: width < 768,
    viewport: sizeAt(width),
  });
  await withIssuePage(context, READER);
  return { close: () => context.close(), page: await context.newPage() };
}

/** How far the page's paused clock moves in one step of `creepClock`. */
const CLOCK_STEP_MS = 25;

/** Moves the page's paused clock on in steps of `CLOCK_STEP_MS` while `check` fails, never past
 *  `until` on the page's own clock, and answers once it holds. React Query hands a read's answer
 *  to the page on a zero-delay timer, so a page whose clock stands still draws nothing new until
 *  its clock moves; the steps move it no further than a rule under test allows. */
async function creepClock(page: Page, until: number, check: () => Promise<void>): Promise<void> {
  await expect(async () => {
    // The paused clock moves only by these steps, so one read of it is the page's own time.
    const now = await page.evaluate(() => Date.now());
    if (now + CLOCK_STEP_MS <= until) await page.clock.runFor(CLOCK_STEP_MS);
    await check();
  }).toPass({ timeout: expectTimeout });
}

/** The time on the page's own clock. */
function pageNow(page: Page): Promise<number> {
  return page.evaluate(() => Date.now());
}

/** How far from a row's start its age ends at most where it stands after the kind (the row's
 *  16 px inset, the 20 px kind mark and its 8 px gap, the 224 px of kind, state and urgency, the
 *  age's gap and its own width), and how far from the line's end at most where it ends the line
 *  (the mark's room, its gap and the row's inset): `ROW-4`, `ROW-5`, the layouts' `style.css`. */
const AGE_AFTER_KIND_MAX = 360;
const AGE_AT_END_ROOM = 64;

/** The list's width under which an open ask's urgency is its flag mark, named by its title, and
 *  from which it is the card's word (`ROW-3`). */
const URGENCY_WORD_FROM = 400;

/** The room two of INFRA-1098's strips take side by side, with the run's 8 px gap (`REC-19`). */
const STRIP_PAIR = (VIEW_PICTURES[1]?.width ?? 0) + 8 + (VIEW_PICTURES[2]?.width ?? 0);

/** A draft a box keeps while its record closes and opens (`BOX-13`). */
const DRAFT = "A draft the record keeps while it closes.";

/** The words of the urgency, as a list of strings. */
const URGENCIES: readonly string[] = URGENCY_WORDS;

/** The asks the list's rows row reads through the address, with the kind and the states their
 *  rows draw, and whether they draw an urgency (`ROW-1` to `ROW-3`). */
const ASK_ROWS: readonly {
  readonly kind: string;
  readonly query: AddressQuery;
  readonly states: readonly string[];
  readonly urgency: "drawn" | "either" | "none";
}[] = [
  {
    kind: KIND_WORDS.question,
    query: { kind: "question", state: "open" },
    states: [STATE_WORDS.waiting],
    urgency: "drawn",
  },
  {
    kind: KIND_WORDS.question,
    query: { kind: "question", state: "answered" },
    states: [STATE_WORDS.answered],
    urgency: "none",
  },
  {
    kind: KIND_WORDS.question,
    query: { kind: "question", state: "closed" },
    states: CLOSED_STATE_WORDS,
    urgency: "none",
  },
  {
    kind: KIND_WORDS.approval,
    query: { kind: "approval" },
    states: APPROVAL_STATE_WORDS,
    urgency: "none",
  },
  {
    kind: KIND_WORDS.decision,
    query: { kind: "decision" },
    states: [STATE_WORDS.answered, STATE_WORDS.waiting],
    urgency: "either",
  },
  { kind: KIND_WORDS.note, query: { kind: "note" }, states: [""], urgency: "none" },
];

/** Fails unless each row of `rows` draws line one as the content says, the age at one place on
 *  every row with the mark beside it, line two in two lines at most and line three with no part
 *  over another (`ROW-1`, `ROW-4` to `ROW-8`). */
function expectRowLines(rows: readonly RowReading[], listWidth: number, at: string): void {
  for (const row of rows) {
    expect.soft(row.kind?.text ?? "", `${at}: row ${row.id}'s kind`).toMatch(KIND_LINE);
    expect.soft(row.activityTime, `${at}: row ${row.id}'s age holds no time`).not.toBeNull();
    expect.soft(row.firstLine, `${at}: row ${row.id} draws no first line`).not.toBeNull();
    expect
      .soft(row.firstLineLines, `${at}: row ${row.id}'s first line, in lines`)
      .toBeLessThanOrEqual(2);
    expect
      .soft(row.avatars, `${at}: row ${row.id}'s avatars beside its first author`)
      .toBeLessThanOrEqual(2);
    expect.soft(row.overlaps, `${at}: row ${row.id}'s meta line`).toEqual([]);
    const age = row.activity;
    if (age === null) continue;
    const kind = row.kind;
    if (kind !== null) {
      const apart = Math.abs((age.top + age.bottom) / 2 - (kind.top + kind.bottom) / 2);
      expect
        .soft(apart, `${at}: row ${row.id}'s age stands ${apart} px off its kind's line`)
        .toBeLessThanOrEqual(4);
    }
    if (listWidth >= AGE_COLUMN_FROM) {
      expect
        .soft(age.right - row.row.left, `${at}: row ${row.id}'s age ends this far from its start`)
        .toBeLessThanOrEqual(AGE_AFTER_KIND_MAX);
    } else {
      expect
        .soft(
          row.row.right - age.right,
          `${at}: row ${row.id}'s age ends this far from the line's end`
        )
        .toBeLessThanOrEqual(AGE_AT_END_ROOM);
    }
    if (row.mark !== null) {
      const gap = row.mark.left - age.right;
      expect
        .soft(gap >= -0.5 && gap <= 9, `${at}: row ${row.id}'s mark stands ${gap} px from its age`)
        .toBe(true);
    }
  }
  const rights = rows.flatMap((row) => (row.activity === null ? [] : [row.activity.right]));
  expect.soft(rights.length, `${at}: the rows that draw an age`).toBe(rows.length);
  expect
    .soft(Math.max(...rights) - Math.min(...rights), `${at}: the ages' right edges, row to row`)
    .toBeLessThanOrEqual(1);
}

/** The list's rows at one width: the largest issue's first page and its asks, then the design
 *  issue's shapes. */
async function expectListRows(
  on: Page,
  seed: LargestIssue,
  shapes: DesignIssue,
  width: number
): Promise<void> {
  const at = `${width} px`;

  // The first page in the sort's order, each row's three lines (LS-1, ROW-1, ROW-4 to ROW-8).
  await gotoThreads(on, allList(seed.key));
  await expectRows(on, `All at ${at}`);
  const rows = await readRows(on);
  expect
    .soft(
      rows.map((row) => row.id),
      `${at}: the first page in the sort's order`
    )
    .toEqual(
      sortThreads(seed.threads, "activity", "newest")
        .slice(0, PAGE_ROWS)
        .map((thread) => thread.id)
    );
  const list = await boxOf(threadsList(on), `the list at ${at}`);
  expectRowLines(rows, list.width, at);

  // Each ask's kind and state, and an open ask's urgency (ROW-1 to ROW-3).
  for (const asks of ASK_ROWS) {
    const where = `${JSON.stringify(asks.query)} at ${at}`;
    await gotoThreads(on, allList(seed.key, asks.query));
    await expectRows(on, where);
    for (const row of await readRows(on)) {
      expect.soft(row.kind?.text ?? "", `${where}: row ${row.id}'s kind`).toBe(asks.kind);
      const state = row.state?.text ?? "";
      expect
        .soft(asks.states.includes(state), `${where}: row ${row.id}'s state "${state}"`)
        .toBe(true);
      if (asks.urgency === "none") {
        expect.soft(row.urgency, `${where}: row ${row.id} draws an urgency`).toBeNull();
      } else if (asks.urgency === "drawn") {
        const urgency = row.urgency;
        const named =
          list.width >= URGENCY_WORD_FROM
            ? (urgency?.text ?? "")
            : (urgency?.title ?? urgency?.label ?? "");
        expect
          .soft(URGENCIES.includes(named), `${where}: row ${row.id}'s urgency "${named}"`)
          .toBe(true);
      }
    }
  }

  // Each row of Waiting on me draws its mark (LS-2).
  await gotoThreads(on, threadsPath(seed.key, undefined, { choice: "waiting" }));
  await expectRows(on, `Waiting on me at ${at}`);
  for (const row of await readRows(on)) {
    expect
      .soft(row.mark?.text ?? "", `${at}: row ${row.id} of Waiting on me draws no mark`)
      .toMatch(/^\d+\+?$/);
  }

  // The daemon's note and an agent's post no person answered stand in no choice (LS-5, LS-7).
  for (const choice of ["all", "mine", "agents"] as const) {
    await gotoThreads(on, threadsPath(shapes.key, undefined, { choice }));
    await expect(
      threadRows(on).first().or(threadsEmpty(on)),
      `${CHOICES[choice]} of the design issue at ${at}`
    ).toBeVisible();
    const ids = await drawnRowIds(on);
    expect
      .soft(ids, `${at}: ${CHOICES[choice]} lists the daemon's note`)
      .not.toContain(shapes.records.daemonNote);
    expect
      .soft(ids, `${at}: ${CHOICES[choice]} lists an agent's post no person answered`)
      .not.toContain(shapes.records.agentPost);
  }

  // The design issue's rows.
  await gotoThreads(on, allList(shapes.key));
  await expectRows(on, `the design issue at ${at}`);
  const shown = new Map((await readRows(on)).map((row) => [row.id, row]));
  expectRowLines([...shown.values()], list.width, `the design issue at ${at}`);

  // A first line cut after a whole word with "…", but a word of 16 characters or more with no
  // space, its whole text the row's title; no "…" on a line that is not cut (ROW-6, U5).
  for (const [name, whole, cut] of [
    ["longWord", DESIGN_LINES.longWord, "either"],
    ["shortWords", DESIGN_LINES.shortWords, "cut"],
    ["short", DESIGN_LINES.short, "whole"],
  ] as const) {
    const line = shown.get(shapes.records[name])?.firstLine ?? null;
    const text = line?.text ?? "";
    expect.soft(line, `${at}: the ${name} row draws its first line`).not.toBeNull();
    expect.soft(cutFault(text, whole), `${at}: the ${name} row's first line`).toBeNull();
    if (cut === "cut") expect.soft(text.endsWith("…"), `${at}: the ${name} row is cut`).toBe(true);
    if (cut === "whole") expect.soft(text, `${at}: the ${name} row is whole`).toBe(whole);
    if (text.endsWith("…")) {
      expect.soft(line?.title ?? "", `${at}: the ${name} row's title`).toBe(whole);
    }
  }

  // An issue reference on a row: its mark and key alone, the possessive kept on the key; an
  // ask's and the spec's addresses: the issue's key, " · " and the name (U9).
  const referenceLine = shown.get(shapes.records.references)?.firstLine;
  const references = referenceLine?.title ?? "";
  expect
    .soft(cutFault(referenceLine?.text ?? "", references), `${at}: the references' two-line cut`)
    .toBeNull();
  expect
    .soft(references, `${at}: the issue reference keeps its possessive`)
    .toContain(`${shapes.referenced}'s`);
  expect
    .soft(references, `${at}: the spec's address reads "key · spec"`)
    .toContain(`${shapes.referenced} · spec`);
  expect
    .soft(references.split(`${shapes.referenced} · `).length - 1, `${at}: the two addresses`)
    .toBe(2);
  expect.soft(references, `${at}: a row draws the issue's title`).not.toContain(REFERENCED_TITLE);
  expect.soft(references, `${at}: a row draws a raw address`).not.toContain("dispatch://");

  // Line three: one name, two avatars, then "+N" and "N replies"; the document's name cut inside
  // its one word with its whole name the part's title (ROW-7, ROW-8, ROW-10).
  const crowded = shown.get(shapes.records.crowded);
  expect.soft(crowded?.person ?? null, `${at}: the crowded row's first author`).not.toBeNull();
  expect.soft(crowded?.avatars ?? 0, `${at}: the crowded row's avatars`).toBe(2);
  expect.soft(crowded?.more?.text ?? "", `${at}: the crowded row's "+N"`).toBe("+3");
  expect.soft(crowded?.replies?.text ?? "", `${at}: the crowded row's count`).toMatch(/6 replies$/);
  const where = shown.get(shapes.records.docText)?.where ?? null;
  const whereText = where?.text ?? "";
  expect.soft(whereText.startsWith("in "), `${at}: "${whereText}" names the document`).toBe(true);
  expect.soft(cutFault(whereText.slice(3), DOCKET_NAME), `${at}: the document's name`).toBeNull();
  if (whereText.endsWith("…")) {
    expect.soft(where?.title ?? "", `${at}: the document part's title`).toBe(DOCKET_NAME);
  }

  // One name for an agent, and the ask card's avatar on its row (U1; the task text of plan v21).
  const agentRow = shown.get(shapes.records.short);
  const avatar = agentRow?.personAvatar ?? null;
  expect.soft(avatar, `${at}: an agent's row draws the ask card's avatar`).not.toBeNull();
  expect
    .soft(Math.round((avatar?.right ?? 0) - (avatar?.left ?? 0)), `${at}: the avatar's width`)
    .toBe(20);
  expect
    .soft(Math.round((avatar?.bottom ?? 0) - (avatar?.top ?? 0)), `${at}: the avatar's height`)
    .toBe(20);
  expect.soft(agentRow?.person?.text ?? "", `${at}: the agent's name`).toContain("Planner");
  expect.soft(agentRow?.person?.text ?? "", `${at}: the agent's id`).not.toContain(PLANNER.id);

  // The open record's row is marked, beside the record and after "Back to the list" (ROW-13).
  await threadRow(on, shapes.records.crowded).getByRole("link").click();
  await expect(openedRecord(on), `${at}: the crowded row opens`).toBeVisible();
  if (width < 2560) await stripControl(on, BACK_TO_LIST).click();
  await expect
    .soft(threadRow(on, shapes.records.crowded), `${at}: the open record's row is marked`)
    .toHaveAttribute("aria-current", "true");
  expect
    .soft(
      (await readRows(on)).filter((row) => row.current).map((row) => row.id),
      `${at}: the rows marked current`
    )
    .toEqual([shapes.records.crowded]);
}

/** Read the initial opening before any test scroll: the head and its controls clear the strip. */
async function expectOpeningClearsStrip(page: Page, at: string): Promise<void> {
  await page.evaluate(() => document.fonts.ready);
  await expect
    .poll(
      async () => {
        const head = await boxOf(recordHead(page), `the initial head at ${at}`);
        const strip = await boxOf(
          threadsView(page).locator("[data-thread-strip]"),
          `the initial strip at ${at}`
        );
        return head.y - strip.y - strip.height;
      },
      { message: `${at}: the initial head clears the strip by 8 px without a test scroll` }
    )
    .toBeGreaterThanOrEqual(7.5);
  const controls = recordHead(page).getByRole("button");
  const count = await settledValue(`${at}: the initial head's control count`, () =>
    controls.count()
  );
  for (let index = 0; index < count; index += 1) {
    const control = controls.nth(index);
    await expect(control, `${at}: an initial head control is wholly on screen`).toBeInViewport({
      ratio: 1,
    });
  }
}

/** Scroll the real split column, then restore it. A head merely in the DOM is not pinned. */
async function expectSplitHeadPinned(page: Page, at: string): Promise<void> {
  const column = recordColumn(page);
  const before = await column.evaluate((element) => element.scrollTop);
  await column.evaluate((element) => {
    element.scrollTop = Math.min(300, element.scrollHeight - element.clientHeight);
  });
  await nextFrames(page);
  expect(
    await column.evaluate((element) => element.scrollTop),
    `${at}: the column actually scrolls`
  ).toBeGreaterThan(0);
  const head = await boxOf(recordHead(page), `the pinned head at ${at}`);
  const port = await boxOf(column, `the record column at ${at}`);
  expect
    .soft(Math.abs(head.y - port.y), `${at}: the existing head stays at the column's top`)
    .toBeLessThanOrEqual(1);
  await expect
    .soft(recordHead(page).getByRole("button").last(), `${at}: the head's controls remain visible`)
    .toBeInViewport();
  await column.evaluate((element, top) => {
    element.scrollTop = top;
  }, before);
}

/** Hold the planned height unless shared panel placement caps it to the available space. */
async function expectChooserHeight(page: Page, width: number, at: string): Promise<void> {
  const panel = listOf(chooserTrigger(page));
  const box = await boxOf(panel, `the chooser panel at ${at}`);
  const cap = await settledValue(`${at}: the chooser panel's height cap`, () =>
    panel.evaluate((element) => Number.parseFloat(getComputedStyle(element).maxHeight))
  );
  const preferred = width < 768 ? 201 : 288;
  const expected = Number.isFinite(cap) ? Math.min(preferred, cap) : preferred;
  expect
    .soft(
      Math.abs(box.height - expected),
      `${at}: the chooser keeps its ${preferred} px open height`
    )
    .toBeLessThanOrEqual(1);
}

/** An alert must be inside the visible client area, not merely in the scrollable DOM. */
async function expectChooserFailure(page: Page, at: string): Promise<void> {
  const alert = listOf(chooserTrigger(page)).getByRole("alert");
  await expect(alert, `${at}: the failed registry line appears`).toHaveText(
    STATE_LINES.agentsFailed
  );
  const placed = await alert.evaluate((element) => {
    const panel = element.closest<HTMLElement>("[data-anchored-panel]");
    if (panel === null) throw new Error("The registry alert has no shared panel.");
    const box = panel.getBoundingClientRect();
    const line = element.getBoundingClientRect();
    const top = box.top + panel.clientTop;
    return line.top >= top && line.bottom <= top + panel.clientHeight;
  });
  expect
    .soft(placed, `${at}: the failure is above the chooser's fold without scrolling`)
    .toBe(true);
}

/** The opened record at one width (`REC-1` to `REC-19`, `U2` to `U5`, `U9`). */
async function expectOpenedRecord(
  on: Page,
  seed: LargestIssue,
  longThread: string,
  shapes: DesignIssue,
  width: number
): Promise<void> {
  const at = `${width} px`;

  // One frame head for every kind, its kind word, and the source line on one line; a record on
  // text names its document beside the quote (U2, REC-1, REC-4, REC-5).
  for (const [what, key, id] of [
    ["a post", shapes.key, shapes.records.crowded],
    ["a note", shapes.key, shapes.records.short],
    ["a comment on text", shapes.key, shapes.records.docText],
    ["an ask", seed.key, seed.order.ask],
  ] as const) {
    await gotoThreads(on, threadsPath(key, id, { choice: "all" }));
    await expect(openedRecord(on), `${at}: ${what} opens`).toBeVisible();
    await expect.soft(recordHead(on), `${at}: ${what}'s frame head`).toBeVisible();
    if (width < 2560) await expectOpeningClearsStrip(on, `${what} at ${at}`);
    await expect
      .soft(headKind(recordHead(on)), `${at}: ${what}'s head names its kind`)
      .toHaveText(HEAD_KIND_LINE);
    if (what !== "an ask") {
      expect
        .soft(
          await linesOf(threadSource(on), `${what}'s source line at ${at}`),
          `${at}: ${what}'s source line`
        )
        .toBe(1);
    }
    if (what === "a comment on text") {
      await expect
        .soft(
          openedRecord(on).getByText(`in ${DOCKET_NAME}`),
          `${at}: the quote names its document`
        )
        .toBeVisible();
      const documentLink = openedRecord(on).getByRole("link", { exact: true, name: DOCKET_NAME });
      const gap = await documentLink.evaluate((element) => {
        const prefix = element.previousElementSibling;
        if (prefix?.firstChild == null) throw new Error("The document has no separate in-prefix.");
        const before = document.createRange();
        before.selectNodeContents(prefix);
        before.setEnd(prefix.firstChild, (prefix.textContent ?? "").trimEnd().length);
        const name = document.createRange();
        name.selectNodeContents(element);
        return name.getBoundingClientRect().left - before.getBoundingClientRect().right;
      });
      expect.soft(gap, `${at}: in and the linked document have a painted space`).toBeGreaterThan(0);
      if (width === 390) {
        expect
          .soft((await boxOf(documentLink, "the document touch target")).height)
          .toBeGreaterThanOrEqual(44);
      }
    }
  }

  // A first line a row cuts stands whole in its record, one press away (ROW-6, U5).
  await gotoThreads(on, threadsPath(shapes.key, shapes.records.shortWords, { choice: "all" }));
  await expect
    .soft(openedRecord(on).getByText(DESIGN_LINES.shortWords), `${at}: the whole first line`)
    .toBeVisible();

  // The thread head's order control, and the fold after two replies on the 858-entry thread
  // (REC-7, REC-8, U3).
  await gotoThreads(on, threadsPath(seed.key, longThread, { choice: "all" }));
  await expect(
    openedRecord(on),
    `${at}: the ${LONG_THREAD_ENTRIES}-entry thread opens`
  ).toBeVisible();
  await expect.soft(threadOrderControl(on), `${at}: the thread head's order control`).toBeVisible();
  await expect(
    foldControl(on),
    `${at}: the ${LONG_THREAD_ENTRIES}-entry thread folds`
  ).toBeVisible();
  const shown = (await readEntries(on)).length - 1;
  expect
    .soft(
      shown >= 2 && shown <= 5,
      `${at}: the ${LONG_THREAD_ENTRIES}-entry thread shows ${shown} replies`
    )
    .toBe(true);
  await expect
    .soft(foldControl(on), `${at}: the fold counts the replies it folds`)
    .toHaveAccessibleName(
      new RegExp(`^Show ${LONG_THREAD_ENTRIES - 1 - shown} earlier replies( \\(\\d+ new\\))?$`)
    );

  // Each entry's words 28 px in under its name, an unread entry's dot between its avatar and its
  // name, Reply on the byline's line, a reply one named indent in (REC-9, REC-10; the task text).
  await gotoThreads(on, threadsPath(shapes.key, shapes.records.crowded, { choice: "all" }));
  await expect(openedRecord(on), `${at}: the crowded post opens`).toBeVisible();
  const parent = recordEntry(on, shapes.records.crowdedParent);
  if (
    (await settledState(`the crowded post's fold at ${at}`, [
      ["folded", foldControl(on)],
      ["whole", parent],
    ])) === "folded"
  ) {
    await foldControl(on).click();
  }
  await expect(parent, `${at}: every reply of the crowded post shows`).toBeVisible();
  const entries = await readEntries(on);
  for (const entry of entries) {
    const { avatar, byline, dot, reply, words } = entry;
    if (avatar === null || byline === null || words === null) {
      expect.soft(`entry ${entry.id} draws no avatar, byline or words`, at).toBe("");
      continue;
    }
    const wordIndent = entry.depth === 0 ? 0 : NAMED_INDENT;
    expect
      .soft(Math.abs(words.left - avatar.left - wordIndent), `${at}: entry ${entry.id}'s words`)
      .toBeLessThanOrEqual(1);
    if (dot === null) {
      expect
        .soft(Math.abs(byline.left - avatar.left - NAMED_INDENT), `${at}: entry ${entry.id}'s name`)
        .toBeLessThanOrEqual(1);
    } else {
      expect
        .soft(
          dot.left >= avatar.right - 0.5 && dot.right <= byline.left + 0.5,
          `${at}: entry ${entry.id}'s unread dot stands between its avatar and its name`
        )
        .toBe(true);
    }
    if (reply !== null) {
      expect
        .soft(
          reply.top >= byline.top - 1 && reply.bottom <= byline.bottom + 1,
          `${at}: entry ${entry.id}'s Reply stands on its byline's line`
        )
        .toBe(true);
    }
  }
  const entryOf = (id: string) => entries.find((entry) => entry.id === id);
  expect
    .soft(entryOf(shapes.records.crowded)?.dot ?? null, `${at}: the reader's own root draws a dot`)
    .toBeNull();
  expect
    .soft(entries.filter((entry) => entry.dot !== null).length, `${at}: the unread replies' dots`)
    .toBeGreaterThan(0);
  const indent =
    (entryOf(shapes.records.crowdedNested)?.avatar?.left ?? 0) -
    (entryOf(shapes.records.crowdedParent)?.avatar?.left ?? 0);
  expect
    .soft(Math.abs(indent - NAMED_INDENT), `${at}: a reply stands ${indent} px in from its entry`)
    .toBeLessThanOrEqual(1);

  // A quote of six lines, then "Show the whole quote" (REC-5).
  await gotoThreads(on, threadsPath(shapes.key, shapes.records.longQuote, { choice: "all" }));
  await expect(recordQuote(on), `${at}: the long quote`).toBeVisible();
  expect
    .soft(await linesOf(recordQuote(on), `the long quote at ${at}`), `${at}: the folded quote`)
    .toBeLessThanOrEqual(6);
  await openedRecord(on).getByRole("button", { exact: true, name: WHOLE_QUOTE }).click();
  await expect
    .poll(() => linesOf(recordQuote(on), `the whole quote at ${at}`), {
      message: `${at}: "${WHOLE_QUOTE}" shows the quote whole`,
    })
    .toBeGreaterThan(6);

  // A reference as the page's unit: an issue's mark, key and title with plain spaces, an
  // address's key, " · " and name, the mark, the key and the joiner on one line (U9).
  await gotoThreads(on, threadsPath(shapes.key, shapes.records.references, { choice: "all" }));
  await expect(openedRecord(on), `${at}: the references' note opens`).toBeVisible();
  const referencedKey = literal(shapes.referenced);
  const issueLink = openedRecord(on)
    .getByRole("link", {
      name: new RegExp(`${referencedKey}('s)? ${literal(REFERENCED_TITLE)}`),
    })
    .first();
  await expect.soft(issueLink, `${at}: an issue reads its mark, key and title`).toBeVisible();
  await expect.soft(issueLink, `${at}: an issue's key and title`).not.toContainText(" · ");
  await expect
    .soft(issueLink.locator("svg").first(), `${at}: an issue's status mark`)
    .toBeVisible();
  expect
    .soft(await referenceRunLines(issueLink, shapes.referenced), `${at}: an issue's mark and key`)
    .toBe(1);
  const specLink = openedRecord(on)
    .getByRole("link", { name: new RegExp(`${referencedKey} · spec`) })
    .first();
  await expect.soft(specLink, `${at}: the spec's address reads "key · spec"`).toBeVisible();
  expect
    .soft(
      await referenceRunLines(specLink, `${shapes.referenced} · `),
      `${at}: the spec's mark, key and " · "`
    )
    .toBe(1);
  await expect
    .soft(
      openedRecord(on).getByRole("link", { name: new RegExp(`${referencedKey} · `) }),
      `${at}: the ask's and the spec's addresses`
    )
    .toHaveCount(2);

  // Every picture at its own size up to the record's width, a run side by side only where it
  // fits (REC-6, REC-19).
  await gotoThreads(on, threadsPath(shapes.key, shapes.records.pictures, { choice: "all" }));
  const run = recordEntry(on, shapes.records.picturesRun).locator("[data-thread-words] img");
  await expect(run, `${at}: the run's four pictures`).toHaveCount(4);
  await expect
    .poll(
      () =>
        run.evaluateAll((images) =>
          images.every(
            (image) => image instanceof HTMLImageElement && image.complete && image.naturalWidth > 0
          )
        ),
      { message: `${at}: the run's pictures load` }
    )
    .toBe(true);
  const placed = await settledValue(`the run's pictures at ${at}`, () =>
    run.evaluateAll((images) =>
      images.map((image) => {
        const imageStyle = getComputedStyle(image);
        const box = image.getBoundingClientRect();
        const words = image.closest("[data-thread-words]");
        const style = words === null ? null : getComputedStyle(words);
        return {
          frame:
            Number.parseFloat(imageStyle.borderLeftWidth) +
            Number.parseFloat(imageStyle.borderRightWidth),
          natural: image instanceof HTMLImageElement ? image.naturalWidth : 0,
          room:
            words === null || style === null
              ? 0
              : words.clientWidth -
                Number.parseFloat(style.paddingLeft) -
                Number.parseFloat(style.paddingRight),
          top: box.top,
          width: box.width,
        };
      })
    )
  );
  for (const [index, picture] of placed.entries()) {
    expect
      .soft(
        Math.abs(picture.width - Math.min(picture.natural + picture.frame, picture.room)),
        `${at}: picture ${index + 1} is ${picture.width} px of its ${picture.natural} px in ${picture.room} px`
      )
      .toBeLessThanOrEqual(1);
  }
  const room = placed[0]?.room ?? 0;
  if (room >= STRIP_PAIR) {
    expect
      .soft(
        Math.abs((placed[0]?.top ?? 0) - (placed[1]?.top ?? 0)),
        `${at}: the two strips stand side by side in ${room} px`
      )
      .toBeLessThanOrEqual(1);
  } else {
    expect
      .soft(
        placed.every(
          (picture, index) => index === 0 || picture.top > (placed[index - 1]?.top ?? 0)
        ),
        `${at}: each picture stands under the last in ${room} px`
      )
      .toBe(true);
  }

  // "Back to the list", Previous and Next thread pinned over the record below a 1,304 px column
  // (REC-18, PH-4).
  await gotoThreads(on, threadsPath(seed.key, seed.longNote, { choice: "all" }));
  await expect(openedRecord(on), `${at}: the long note opens`).toBeVisible();
  if (width < 2560) {
    await expectOpeningClearsStrip(on, `the long note at ${at}`);
    await openedRecord(on).getByText("Paragraph 60 of the long note.").scrollIntoViewIfNeeded();
    for (const name of [BACK_TO_LIST, PREVIOUS_THREAD, NEXT_THREAD] as const) {
      await expect
        .soft(stripControl(on, name), `${at}: ${name} stays on screen at the record's foot`)
        .toBeInViewport();
    }
  } else {
    await expect
      .soft(stripControl(on, BACK_TO_LIST), `${at}: the split draws "${BACK_TO_LIST}"`)
      .toHaveCount(0);
    await expectSplitHeadPinned(on, at);
  }
}

/** The one box at one width: its place in both orders, its field and its send, a draft kept, and
 *  a refused send held to one press (`BOX-1` to `BOX-15`, `U4`). `post` is a post of the reader's
 *  this width replies in. */
async function expectOneBox(
  on: Page,
  seed: LargestIssue,
  post: string,
  width: number
): Promise<void> {
  const at = `${width} px`;
  await gotoThreads(on, threadsPath(seed.key, seed.order.post, { choice: "all" }));
  await expect(openedRecord(on), `${at}: the reader's post opens`).toBeVisible();
  await expect.soft(recordTextboxes(on), `${at}: the record draws one box`).toHaveCount(1);
  await expect.soft(footBox(on), `${at}: the box next to the newest reply`).toHaveCount(1);
  await expect
    .soft(footBox(on).getByText(/Replying to/), `${at}: the standing foot box has no reply chip`)
    .toHaveCount(0);
  // Earlier width cases can mark these replies read. Reveal the first reply if U3 folded it.
  const firstReply = openedRecord(on).getByText(ORDER_REPLIES[0] ?? "", { exact: true });
  if (
    (await settledState(`the first reply at ${at}`, [
      ["folded", foldControl(on)],
      ["shown", firstReply],
    ])) === "folded"
  ) {
    await foldControl(on).click();
  }
  expect
    .soft(await replyOrder(on, footBox(on)), `${at}: Oldest first`)
    .toEqual(["reply 1", "reply 2", "reply 3", "box"]);
  await threadOrderControl(on).click();
  expect
    .soft(await replyOrder(on, footBox(on)), `${at}: Newest first`)
    .toEqual(["box", "reply 3", "reply 2", "reply 1"]);
  await expect
    .soft(footBox(on).getByText(/Replying to/), `${at}: Newest first keeps the foot chip absent`)
    .toHaveCount(0);
  await threadOrderControl(on).click();
  await expect(threadOrderControl(on), `${at}: the order is back`).toHaveAccessibleName(
    `Thread order: ${SORT_ORDER.oldest}`
  );

  // The card's field, 96 px whatever it holds, and its filled Reply at the right end of the box's
  // line (BOX-3, BOX-7).
  const field = footBox(on).getByRole("textbox", { exact: true, name: REPLY });
  const fieldBox = await boxOf(field, `the field at ${at}`);
  expect
    .soft(
      Math.abs(fieldBox.height - BOX_FIELD_HEIGHT),
      `${at}: the field is ${fieldBox.height} px tall`
    )
    .toBeLessThanOrEqual(1);
  const box = await boxOf(footBox(on), `the box at ${at}`);
  const send = await boxOf(footSend(on), `the send at ${at}`);
  expect
    .soft(Math.abs(box.x + box.width - (send.x + send.width)), `${at}: Reply ends the box's line`)
    .toBeLessThanOrEqual(1);
  expect
    .soft(
      send.y >= fieldBox.y + fieldBox.height - 1,
      `${at}: Reply stands on the line under the field`
    )
    .toBe(true);
  const fill = await footSend(on).evaluate((element) => getComputedStyle(element).backgroundColor);
  expect
    .soft(/^transparent$|^rgba\(\d+, \d+, \d+, 0\)$/.test(fill), `${at}: Reply's fill is "${fill}"`)
    .toBe(false);
  await field.fill(["One.", "Two.", "Three.", "Four.", "Five.", "Six."].join("\n"));
  const grown = await boxOf(field, `the field with six lines at ${at}`);
  expect
    .soft(
      Math.abs(grown.height - BOX_FIELD_HEIGHT),
      `${at}: six lines make the field ${grown.height} px`
    )
    .toBeLessThanOrEqual(1);

  // A draft kept while the record closes and opens again (BOX-13).
  await field.fill(DRAFT);
  await on.keyboard.press("Escape");
  await on.keyboard.press("Escape");
  await expect(openedRecord(on), `${at}: Escape closes the record`).toHaveCount(0);
  await on.goBack();
  await expect(openedRecord(on), `${at}: Back opens the record again`).toBeVisible();
  await expect.soft(field, `${at}: the box keeps its draft`).toHaveValue(DRAFT);
  await field.fill("");

  // A refused send: one line with Retry, the send held while it stands, so one press sends once
  // and Retry sends the same words (BOX-12).
  const path = `/api/v1/issues/${seed.key}/comments`;
  const refused = await refuseFirst(on, "POST", new RegExp(`^${literal(path)}$`));
  try {
    await gotoThreads(on, threadsPath(seed.key, post, { choice: "all" }));
    await expect(openedRecord(on), `${at}: a post of the reader's opens`).toBeVisible();
    const words = `A reply refused once at ${width} px.`;
    await footBox(on).getByRole("textbox", { exact: true, name: REPLY }).fill(words);
    await footSend(on).click();
    await expect
      .soft(footBox(on).getByText(STATE_LINES.replyRefused), `${at}: the refusal's one line`)
      .toHaveCount(1);
    await expect.soft(footSend(on), `${at}: the send is held while the line stands`).toBeDisabled();
    await footSend(on).click({ force: true });
    const retried = on.waitForResponse(
      (response) =>
        response.request().method() === "POST" && new URL(response.url()).pathname === path
    );
    await footBox(on).getByRole("button", { exact: true, name: RETRY }).click();
    expect.soft((await retried).status(), `${at}: Retry's send`).toBe(201);
    await expect
      .soft(
        footBox(on).getByText(STATE_LINES.replyRefused),
        `${at}: the line goes once Retry sends`
      )
      .toHaveCount(0);
    await nextFrames(on);
    expect.soft(refused.bodies.length, `${at}: the sends of the press and of Retry`).toBe(2);
    expect
      .soft(
        refused.bodies.every((body) => body.includes(words)),
        `${at}: Retry sends the same words`
      )
      .toBe(true);
  } finally {
    await on.unrouteAll({ behavior: "ignoreErrors" });
  }
}

/** The registry's sessions by name, as the chooser lists them. */
const CHOOSER_NAMES: readonly string[] = Object.values(CHOOSER_AGENTS).map((agent) => agent.name);

/** Filter expands in its own frame; every Thread order row can be revealed inside View. */
async function expectThreadPanels(page: Page, width: number): Promise<void> {
  const at = `${width} px`;
  const controls =
    (await barForm(page)) === "phone" ? await openPhoneOptions(page) : threadsBar(page);
  const filter = control(controls, CONTROL.panelTrigger);
  await filter.click();
  const panel = page.getByRole("dialog", { exact: true, name: FILTER });
  const kind = listTrigger(panel, "Kind");
  await kind.click();
  const choices = listOf(kind);
  await expect(choices.getByRole("combobox", { name: "Search kinds" })).toBeFocused();
  await expect(choices.getByRole("option")).toHaveCount(Object.keys(KIND_FILTER_WORDS).length);
  const expanded = await boxOf(choices, `Kind's expanded list at ${at}`);
  const room = await panel.evaluate((element) => {
    const style = getComputedStyle(element);
    return (
      element.clientWidth -
      Number.parseFloat(style.paddingLeft) -
      Number.parseFloat(style.paddingRight)
    );
  });
  expect(
    Math.abs(expanded.width - room),
    `${at}: Kind's list takes Filter's content width`
  ).toBeLessThanOrEqual(1);
  for (const name of ["State", "With"]) {
    const following = await boxOf(listTrigger(panel, name), `${name} after Kind at ${at}`);
    expect(
      following.y - expanded.y - expanded.height,
      `${at}: ${name} stays below Kind's list`
    ).toBeGreaterThanOrEqual(0);
  }
  await page.keyboard.press("Escape");
  await expect(choices, `${at}: Escape closes Kind alone`).toHaveCount(0);
  await expect(panel, `${at}: Filter stays open`).toBeVisible();
  await filter.click();

  const view = control(controls, CONTROL.displayMenu);
  await view.click();
  const menu = page.getByRole("dialog", { exact: true, name: VIEW });
  if (width >= 768) {
    const trigger = await boxOf(view, `View's trigger at ${at}`);
    const opened = await boxOf(menu, `View's menu at ${at}`);
    expect(
      Math.abs(opened.x + opened.width - trigger.x - trigger.width),
      `${at}: View opens on its trigger's right edge`
    ).toBeLessThanOrEqual(1);
  }
  const order = menu.getByRole("group", { name: THREAD_ORDER_SECTION });
  for (const name of [SORT_ORDER.oldest, SORT_ORDER.newest]) {
    const option = order.getByRole("radio", { exact: true, name });
    const row = option.locator("..");
    await row.scrollIntoViewIfNeeded();
    await expect(row, `${at}: Thread order's complete ${name} row is on screen`).toBeInViewport({
      ratio: 1,
    });
    await expect(option, `${at}: Thread order's ${name} is reachable`).toBeEnabled();
    const whole = await row.evaluate((element) => {
      const panel = element.closest<HTMLElement>("[data-anchored-panel]");
      if (panel === null) throw new Error("The Thread order row has no shared panel.");
      const row = element.getBoundingClientRect();
      const box = panel.getBoundingClientRect();
      const top = box.top + panel.clientTop;
      const left = box.left + panel.clientLeft;
      return (
        row.top >= top - 0.5 &&
        row.bottom <= top + panel.clientHeight + 0.5 &&
        row.left >= left - 0.5 &&
        row.right <= left + panel.clientWidth + 0.5
      );
    });
    expect(whole, `${at}: Thread order's complete ${name} row is inside View after reveal`).toBe(
      true
    );
  }
  await view.click();
  if ((await barForm(page)) === "phone") {
    await page.keyboard.press("Escape");
    await expect(phoneOptions(page)).toHaveCount(0);
  }
}

/** New thread at one width: its place in the bar, the bar's controls and form, and its chooser's
 *  states (`NEW-1` to `NEW-19`, `SF-1`, `PH-2`). */
async function expectNewThread(
  on: Page,
  browser: Browser,
  seed: LargestIssue,
  width: number
): Promise<void> {
  const at = `${width} px`;
  await gotoThreads(on, allList(seed.key));
  await expectRows(on, `All at ${at}`);
  const button = newThreadButton(on);
  await expect.soft(button, `${at}: the bar draws one New thread`).toHaveCount(1);
  await expect
    .soft(button, `${at}: New thread is a plain action`)
    .not.toHaveAttribute("aria-pressed", /./);
  const action = await boxOf(button, `New thread at ${at}`);
  const firstRow = await boxOf(threadRows(on).first(), `the first row at ${at}`);
  expect
    .soft(action.y + action.height <= firstRow.y + 0.5, `${at}: New thread stands above the rows`)
    .toBe(true);

  if ((await barForm(on)) === "line") {
    // The bar's controls in main's order on one line, New thread last (SF-1, NEW-1).
    const named = [
      ["the search box", searchBox(on)],
      ["the switch", choiceSwitch(on)],
      [FILTER, filterTrigger(on)],
      [VIEW, control(threadsBar(on), CONTROL.displayMenu)],
      [NEW_THREAD, button],
    ] as const;
    const placed: [string, number, number][] = [];
    for (const [name, part] of named) {
      const shape = await boxOf(part, `${name} at ${at}`);
      placed.push([name, shape.x, shape.y + shape.height / 2]);
    }
    expect
      .soft(
        [...placed].sort((one, other) => one[1] - other[1]).map(([name]) => name),
        `${at}: the bar's order`
      )
      .toEqual(named.map(([name]) => name));
    const middles = placed.map(([, , middle]) => middle);
    expect
      .soft(Math.max(...middles) - Math.min(...middles), `${at}: the bar's controls on one line`)
      .toBeLessThanOrEqual(2);

    // With a filter on: Filter's count, and in the wide line the whole chip in the line or its
    // more-chips panel and the × beside Filter; View and New thread stand inside the list (SF-1,
    // SF-4). The × follows the form the shared bar draws, not a width: it stands in the wide line
    // alone (`components/ControlRow.tsx`, `clearShown`), and the bar fits its form to its own
    // width, wide at the 870 px of 1024 px with one filter on (`ControlRow.test.tsx`, "with +N
    // more whole, at 870 and 934 px").
    await gotoThreads(on, allList(seed.key, { kind: "question" }));
    await expect
      .soft(filterTrigger(on), `${at}: Filter counts one field`)
      .toHaveAccessibleName(`${FILTER} · 1`);
    // The bar's form with one filter on: the wide line keeps Filter's word, and the narrow one
    // draws its mark and count alone, so the two Filter shapes are the states it chooses between.
    const form = await settledState(`${at}: Filter's form with one filter on`, [
      ["wide", filterTrigger(on).filter({ hasText: FILTER })],
      ["narrow", filterTrigger(on).filter({ hasNotText: FILTER })],
    ]);
    const wide = form === "wide";
    if (!wide) {
      await expect.soft(clearFiltersButton(on), `${at}: the narrow bar draws no ×`).toHaveCount(0);
    } else {
      await expect
        .soft(await openFilterChip(on, "Kind: Question"), `${at}: the chip`)
        .toHaveAccessibleName("Remove Kind: Question filter");
      await expect.soft(clearFiltersButton(on), `${at}: the × beside Filter`).toBeVisible();
    }
    const list = await boxOf(threadsList(on), `the list at ${at}`);
    for (const [name, part] of [
      [VIEW, control(threadsBar(on), CONTROL.displayMenu)],
      [NEW_THREAD, button],
    ] as const) {
      const shape = await boxOf(part, `${name} with a filter at ${at}`);
      expect
        .soft(
          shape.x >= list.x - 0.5 && shape.x + shape.width <= list.x + list.width + 0.5,
          `${at}: ${name} stands inside the list`
        )
        .toBe(true);
    }
    if (wide) {
      await (await openFilterChip(on, "Kind: Question")).click();
      await expectAddress(on, threadsPath(seed.key), { choice: "all" });
      await expectCount(on, LARGEST_THREADS, `${at}: the chip removes Kind's filter`);
    }
  } else {
    // The phone's one bar: the choice that is on in its name place, then Search threads, Thread
    // options and New thread, the switch in the panel; the search box in the choice's place with
    // "Close search" after it (PH-2).
    await expect
      .soft(phoneChoice(on), `${at}: the bar names the choice that is on`)
      .toHaveText(CHOICES.all);
    await expect.soft(choiceSwitch(on), `${at}: the switch stands in the panel`).toBeHidden();
    const named = [
      ["the choice", phoneChoice(on)],
      [SEARCH_THREADS, phoneControl(on, SEARCH_THREADS)],
      [THREAD_OPTIONS, phoneControl(on, THREAD_OPTIONS)],
      [NEW_THREAD, phoneControl(on, NEW_THREAD)],
    ] as const;
    const placed: [string, number][] = [];
    for (const [name, part] of named)
      placed.push([name, (await boxOf(part, `${name} at ${at}`)).x]);
    expect
      .soft(
        [...placed].sort((one, other) => one[1] - other[1]).map(([name]) => name),
        `${at}: the phone bar's order`
      )
      .toEqual(named.map(([name]) => name));
    await gotoThreads(on, threadsPath(seed.key, undefined, { choice: "waiting" }));
    await expect
      .soft(phoneChoice(on), `${at}: Waiting on me with its count in the bar's name place`)
      .toHaveText(new RegExp(`^${literal(CHOICES.waiting)}\\D*${seed.waiting.size}$`));
    await phoneControl(on, SEARCH_THREADS).click();
    await expect.soft(searchBox(on), `${at}: the open search box`).toBeVisible();
    await expect.soft(phoneChoice(on), `${at}: the box stands in the choice's place`).toBeHidden();
    const box = await boxOf(searchBox(on), `the search box at ${at}`);
    const close = await boxOf(phoneControl(on, CLOSE_SEARCH), `Close search at ${at}`);
    expect.soft(close.x >= box.x + box.width - 0.5, `${at}: Close search after the box`).toBe(true);
    await expect.soft(phoneControl(on, NEW_THREAD), `${at}: New thread stays`).toBeVisible();
    await expect
      .soft(phoneControl(on, THREAD_OPTIONS), `${at}: Thread options stays`)
      .toBeVisible();
    await phoneControl(on, CLOSE_SEARCH).click();
    await expect.soft(phoneChoice(on), `${at}: Close search brings the choice back`).toBeVisible();
    await expect
      .soft(phoneControl(on, SEARCH_THREADS), `${at}: the focus goes back to Search threads`)
      .toBeFocused();
  }
  await gotoThreads(on, allList(seed.key));
  await expectThreadPanels(on, width);

  // The chooser, AgentRecipientList's single-choice form: its list open as New thread opens, with
  // the caret in its filter, the shared SearchBox; the label "Agent" and the trigger's words
  // "Choose an agent"; the issue's own agent first and the others by name, read through the
  // options' roles; its matching-nothing line; and "Agent (optional)" in post mode (NEW-4 to
  // NEW-9, NEW-14, NEW-17).
  await gotoThreads(on, allList(seed.key));
  await newThreadButton(on).click();
  await expect(newThreadPanel(on), `${at}: New thread opens`).toBeVisible();
  await expect
    .soft(chooserForm(on), `${at}: the chooser is AgentRecipientList's single choice`)
    .toHaveCount(1);
  await expect.soft(chooserSearch(on), `${at}: the caret in the chooser's filter`).toBeFocused();
  await expect
    .soft(chooserSearch(on), `${at}: the chooser's filter is the shared SearchBox`)
    .toHaveAttribute("data-control", CONTROL.searchBox);
  await expect
    .soft(chooserTrigger(on), `${at}: the chooser's label and its trigger's words`)
    .toHaveAccessibleName(`${CHOOSER} ${CHOOSE_AN_AGENT}`);
  await expect(
    chooserOption(on, CHOOSER_AGENTS.checker.name),
    `${at}: the chooser lists the issue's own agent`
  ).toBeVisible();
  const agents = (await chooserOptions(on)).flatMap((option) => {
    const name = CHOOSER_NAMES.find((one) => option.name.startsWith(`${one},`));
    return name === undefined ? [] : [name];
  });
  expect
    .soft(agents, `${at}: the issue's own agent first, then the others by name`)
    .toEqual([
      CHOOSER_AGENTS.checker.name,
      ...CHOOSER_NAMES.filter((name) => name !== CHOOSER_AGENTS.checker.name).sort(),
    ]);
  await expectChooserHeight(on, width, `${at}: loaded`);
  await chooserSearch(on).fill(NO_MATCH_WORD);
  await expect
    .soft(on.getByText(noAgentMatch(NO_MATCH_WORD)), `${at}: the chooser's matching-nothing line`)
    .toBeVisible();
  await expectChooserHeight(on, width, `${at}: no match`);
  await shutChooser(on);
  await postMode(on);
  await expect
    .soft(chooserTrigger(on), `${at}: the chooser's label in post mode`)
    .toHaveAccessibleName(/^Agent \(optional\)/);

  // The loading line while the registry is read (NEW-13).
  const loading = await freshPage(browser, width);
  try {
    await installFaults(loading.page, [{ answer: "hold", path: /^\/api\/v1\/agents$/ }]);
    await gotoThreads(loading.page, allList(seed.key));
    await newThreadButton(loading.page).click();
    await expect
      .soft(loading.page.getByText(STATE_LINES.agentsLoading), `${at}: the loading line`)
      .toBeVisible();
    await expectChooserHeight(loading.page, width, `${at}: loading`);
  } finally {
    await loading.close();
  }

  // The failed line with no Retry, and the registry read again within 15 s (NEW-15).
  const failed = await freshPage(browser, width);
  try {
    let reads = 0;
    failed.page.on("request", (request) => {
      if (new URL(request.url()).pathname === "/api/v1/agents") reads += 1;
    });
    await installFaults(failed.page, [{ answer: "fail", path: /^\/api\/v1\/agents$/ }]);
    await failed.page.clock.install();
    await gotoThreads(failed.page, allList(seed.key));
    await newThreadButton(failed.page).click();
    // The failed line stands in the chooser's open list, portalled out of New thread.
    const list = listOf(chooserTrigger(failed.page));
    await expect
      .soft(
        list.getByText(STATE_LINES.agentsFailed),
        `${at}: the failed line in the chooser's list`
      )
      .toBeVisible();
    await expectChooserHeight(failed.page, width, `${at}: failed`);
    await expectChooserFailure(failed.page, at);
    await expect
      .soft(
        list.getByRole("button", { exact: true, name: RETRY }),
        `${at}: the failed line offers Retry`
      )
      .toHaveCount(0);
    const before = reads;
    await failed.page.clock.runFor(15_000);
    await expect
      .poll(() => reads, { message: `${at}: the registry is read again within 15 s` })
      .toBeGreaterThan(before);
  } finally {
    await failed.close();
  }
}

/** The pages at one width: 20 rows a page, the shared `Pager`'s words, its place and look, its
 *  busy state, a new page from the list's top, and the pages each choice and search keep
 *  (`PG-1` to `PG-8`). */
async function expectPages(on: Page, seed: LargestIssue, width: number): Promise<void> {
  const at = `${width} px`;
  const sorted = sortThreads(seed.threads, "activity", "newest").map((thread) => thread.id);
  const pages = Math.ceil(LARGEST_THREADS / PAGE_ROWS);
  const pager = threadsPager(on);
  await gotoThreads(on, allList(seed.key));
  await expectCount(on, LARGEST_THREADS, `All at ${at}`);
  await expect.soft(threadRows(on), `${at}: rows a page`).toHaveCount(PAGE_ROWS);
  await expect
    .soft(pager.getByText(`Page 1 of ${pages}`, { exact: true }), `${at}: the Pager's page`)
    .toBeVisible();
  await expect
    .soft(pager.getByRole("button", { exact: true, name: PREVIOUS_PAGE }), `${at}: on page 1`)
    .toBeDisabled();
  await expect
    .soft(pager.getByRole("combobox").or(pager.locator("select")), `${at}: a page-size pick`)
    .toHaveCount(0);

  // Pinned at the foot of the list's view with its top hairline and shade (PG-2).
  const look = await pager.evaluate((element) => {
    const style = getComputedStyle(element);
    return { hairline: Number.parseFloat(style.borderTopWidth), shade: style.boxShadow };
  });
  expect.soft(look.hairline, `${at}: the Pager's top hairline`).toBeGreaterThanOrEqual(1);
  expect.soft(look.shade, `${at}: the Pager's shade`).not.toBe("none");
  const foot = await boxOf(pager, `the Pager at ${at}`);
  const last = await boxOf(threadRows(on).last(), `the last row at ${at}`);
  if (last.y + last.height > foot.y + 0.5) {
    await expect
      .soft(pager, `${at}: rows pass under the Pager, which stays at the list's foot`)
      .toBeInViewport({ ratio: 1 });
  }

  // The next page: aria-busy while it reads, then 21 to 40, from the list's top (PG-2, PG-3,
  // PG-5, PG-6).
  await threadRows(on).last().scrollIntoViewIfNeeded();
  const gate = await gateRequests(on, "GET", PAGE_READS.path, (url) =>
    url.searchParams.has("before")
  );
  try {
    await pager.getByRole("button", { exact: true, name: NEXT_PAGE }).click();
    await expect
      .soft(
        pager.locator('[aria-busy="true"]').or(pager.and(on.locator('[aria-busy="true"]'))),
        `${at}: the Pager is busy while the page reads`
      )
      .not.toHaveCount(0);
  } finally {
    gate.release();
  }
  await expect(pager.getByText(PAGER_COUNT), `${at}: the second page`).toHaveText(
    `Threads 21–40 of ${LARGEST_THREADS}`
  );
  await expect
    .soft(pager.getByText(`Page 2 of ${pages}`, { exact: true }), `${at}: the second page's number`)
    .toBeVisible();
  expect
    .soft(await drawnRowIds(on), `${at}: the second page's rows`)
    .toEqual(sorted.slice(PAGE_ROWS, 2 * PAGE_ROWS));
  await expect
    .soft(threadRows(on).first(), `${at}: a new page starts at the list's top`)
    .toBeInViewport();

  // Each choice keeps its own pages, and so does a search (PG-4).
  await pressChoice(on, "mine");
  await expectRows(on, `Mine at ${at}`);
  await pressChoice(on, "all");
  await expect
    .soft(pager.getByText(PAGER_COUNT), `${at}: All keeps its page`)
    .toHaveText(`Threads 21–40 of ${LARGEST_THREADS}`);
  await openSearch(on);
  await searchBox(on).fill(SEARCH_WORD);
  await expectCount(on, searchHits(seed.threads, SEARCH_WORD).size, `the search at ${at}`);
  await searchBox(on).fill("");
  await expect
    .soft(pager.getByText(PAGER_COUNT), `${at}: All keeps its page through a search`)
    .toHaveText(`Threads 21–40 of ${LARGEST_THREADS}`);
}

/** Fails unless the switch, or on a phone the bar's name place, says `choice` is on. */
async function expectChoiceOn(
  on: Page,
  form: "line" | "phone",
  choice: Choice,
  where: string
): Promise<void> {
  if (form === "line") {
    await expect
      .soft(choicePart(on, choice), `${where}: the switch marks ${CHOICES[choice]}`)
      .toHaveAttribute("aria-pressed", "true");
  } else {
    await expect
      .soft(phoneChoice(on), `${where}: the bar names ${CHOICES[choice]}`)
      .toHaveText(new RegExp(`^${literal(CHOICES[choice])}(\\D*\\d+)?$`));
  }
}

/** The four choices at one width: their switch, Waiting on me's count, the choice in the address
 *  and after a reload, a change that keeps the rest of the address, and the switch's keys
 *  (`CH-1` to `CH-10`). */
async function expectChoices(on: Page, seed: LargestIssue, width: number): Promise<void> {
  const at = `${width} px`;
  const listPath = `/issues/${seed.key}/threads`;
  const waitingName = new RegExp(`^${literal(CHOICES.waiting)} ${seed.waiting.size}$`);
  await gotoThreads(on, threadsPath(seed.key));
  const form = await barForm(on);
  if (form === "phone") {
    await expectChoiceOn(on, form, "waiting", at);
    await openPhoneOptions(on);
  }

  // The switch "Thread list" in the order Waiting on me, Mine, All, Agents, Waiting on me with
  // its count, the choice that is on marked (CH-1, CH-3, CH-9).
  const choices = ["waiting", "mine", "all", "agents"] as const;
  const lefts: number[] = [];
  for (const choice of choices) {
    lefts.push((await boxOf(anyChoicePart(on, choice), `${CHOICES[choice]} at ${at}`)).x);
  }
  expect
    .soft(lefts, `${at}: the switch's order`)
    .toEqual([...lefts].sort((one, other) => one - other));
  await expect
    .soft(anyChoicePart(on, "waiting"), `${at}: Waiting on me's count`)
    .toHaveAccessibleName(waitingName);
  for (const choice of choices) {
    await expect
      .soft(anyChoicePart(on, choice), `${at}: ${CHOICES[choice]}'s mark`)
      .toHaveAttribute("aria-pressed", choice === "waiting" ? "true" : "false");
  }
  if (form === "phone") {
    await on.keyboard.press("Escape");
    await expect(phoneOptions(on), `${at}: Thread options shuts`).toHaveCount(0);
  }

  // The choice in the address and after a reload, Waiting on me's count standing (CH-5).
  await gotoThreads(on, threadsPath(seed.key, undefined, { choice: "mine" }));
  await expectChoiceOn(on, form, "mine", `the address at ${at}`);
  await on.reload();
  await expect(threadsView(on), `${at}: Threads after a reload`).toBeVisible();
  await expectChoiceOn(on, form, "mine", `a reload at ${at}`);
  if (form === "phone") await openPhoneOptions(on);
  await expect
    .soft(anyChoicePart(on, "waiting"), `${at}: Waiting on me's count after a reload`)
    .toHaveAccessibleName(waitingName);
  if (form === "phone") await on.keyboard.press("Escape");

  // A press keeps the search, the filters and the sort (SF-10).
  const kept = { kind: "note", order: "oldest", q: SEARCH_WORD, sort: "started" } as const;
  await gotoThreads(on, threadsPath(seed.key, undefined, { choice: "all", ...kept }));
  await pressChoice(on, "mine");
  await expectAddress(on, listPath, { choice: "mine", ...kept });

  // Each part a Tab stop, pressed by Enter or Space, keeping the rest of the address (CH-10).
  await gotoThreads(on, threadsPath(seed.key, undefined, { choice: "all", ...kept }));
  if (form === "phone") await openPhoneOptions(on);
  await anyChoicePart(on, "waiting").focus();
  await on.keyboard.press("Tab");
  await expect.soft(anyChoicePart(on, "mine"), `${at}: Tab moves to Mine`).toBeFocused();
  await on.keyboard.press("Enter");
  await expectAddress(on, listPath, { choice: "mine", ...kept });
  if (form === "phone") await openPhoneOptions(on);
  await anyChoicePart(on, "agents").focus();
  await on.keyboard.press("Space");
  await expectAddress(on, listPath, { choice: "agents", ...kept });
}

/** The empty, loading and failed states at one width, each forced through the harness
 *  (`ST-1` to `ST-15`). `empty` is an issue with no thread; `far` a record no first page holds.
 *  A record's three lines are held to the frame of `seed`'s comment opened at the same width. */
async function expectStates(
  on: Page,
  seed: LargestIssue,
  empty: string,
  far: string,
  width: number
): Promise<void> {
  const at = `${width} px`;
  const list = threadsList(on);
  const retry = (scope: Locator) => scope.getByRole("button", { exact: true, name: RETRY }).first();
  const fresh = async (faults: readonly Fault[]) => {
    await on.unrouteAll({ behavior: "ignoreErrors" });
    await installFaults(on, faults);
  };
  // On a phone the properties follow the content itself, not an empty viewport reserved for
  // the outline's absent footer. Keep the state selector asserted before measuring its stage.
  const expectShortState = async (state: Locator, name: string) => {
    if (width > 760) return;
    await expect(state, `${at}: ${name} is the state being measured`).toBeVisible();
    await expect(threadsView(on), `${at}: ${name} draws Threads`).toHaveCount(1);
    const properties = on.getByRole("complementary", {
      exact: true,
      name: CONTROL_LABELS.issue_properties,
    });
    await expect(properties, `${at}: ${name} draws Issue properties`).toHaveCount(1);
    const [stage, column, sidebar] = await Promise.all([
      boxOf(threadsView(on), `${at}: ${name}'s Threads content`),
      boxOf(issueColumn(on), `${at}: ${name}'s body column`),
      boxOf(properties, `${at}: ${name}'s Issue properties`),
    ]);
    const viewport = await on.evaluate(() => window.innerHeight);
    expect.soft(stage.height, `${at}: ${name} is shorter than a viewport`).toBeLessThan(viewport);
    expect
      .soft(column.height, `${at}: ${name} has no viewport-height floor`)
      .toBeLessThan(viewport);
    const bottom = stage.y + stage.height;
    expect
      .soft(
        Math.abs(column.y + column.height - bottom),
        `${at}: ${name} leaves no blank floor below Threads`
      )
      .toBeLessThanOrEqual(1);
    expect
      .soft(Math.abs(sidebar.y - bottom), `${at}: ${name}'s properties follow Threads`)
      .toBeLessThanOrEqual(1);
  };

  // Nothing open: no record column at any width, and no line in its place (ST-6).
  await fresh([]);
  await gotoThreads(on, allList(seed.key));
  await expectRows(on, `All at ${at}`);
  await expect.soft(recordColumn(on), `${at}: a record column with nothing open`).toHaveCount(0);
  await expect
    .soft(
      threadsView(on).getByText("Open a thread from the list, or start one with New thread."),
      `${at}: today's line`
    )
    .toHaveCount(0);

  // The empty lines, New thread at the list's head with All's (ST-3 to ST-5).
  await gotoThreads(on, allList(empty));
  await expect
    .soft(threadsEmpty(on).getByText(STATE_LINES.emptyAll), `${at}: All's empty line`)
    .toBeVisible();
  await expect.soft(newThreadButton(on), `${at}: New thread beside the empty line`).toBeVisible();
  await expectShortState(threadsEmpty(on).getByText(STATE_LINES.emptyAll), "All's empty list");
  for (const [choice, line] of [
    ["mine", STATE_LINES.emptyMine],
    ["waiting", STATE_LINES.emptyWaiting],
    ["agents", STATE_LINES.emptyAgents],
  ] as const) {
    await gotoThreads(on, threadsPath(empty, undefined, { choice }));
    await expect
      .soft(threadsEmpty(on).getByText(line), `${at}: ${CHOICES[choice]}'s empty line`)
      .toBeVisible();
    await expectShortState(threadsEmpty(on).getByText(line), `${CHOICES[choice]}'s empty list`);
  }

  // Loading the list: the bar at once and the line in the rows' place (ST-1).
  await fresh([{ ...PAGE_READS, answer: "hold" }]);
  await gotoThreads(on, allList(seed.key));
  await expect
    .soft(list.getByText(STATE_LINES.listLoading), `${at}: the loading line`)
    .toBeVisible();
  await expect.soft(newThreadButton(on), `${at}: the bar while the list loads`).toBeVisible();
  const search = (await barForm(on)) === "phone" ? phoneControl(on, SEARCH_THREADS) : searchBox(on);
  await expect.soft(search, `${at}: the search while the list loads`).toBeVisible();
  await expectShortState(list.getByText(STATE_LINES.listLoading), "the loading list");

  // A failed page, a failed search page and the older build, each with Retry (ST-7, ST-8, ST-15).
  await fresh([{ ...PAGE_READS, answer: "fail" }]);
  await gotoThreads(on, allList(seed.key));
  await expect.soft(list.getByText(STATE_LINES.listFailed), `${at}: a failed page`).toBeVisible();
  await expect.soft(retry(list), `${at}: a failed page's Retry`).toBeVisible();
  await expectShortState(list.getByText(STATE_LINES.listFailed), "the failed list");
  await fresh([{ ...PAGE_READS, answer: "fail", when: (url) => url.searchParams.has(ADDRESS.q) }]);
  await gotoThreads(on, allList(seed.key, { q: SEARCH_WORD }));
  await expect
    .soft(list.getByText(STATE_LINES.searchFailed), `${at}: a failed search`)
    .toBeVisible();
  await expect.soft(retry(list), `${at}: a failed search's Retry`).toBeVisible();
  await expect.soft(searchBox(on), `${at}: the box keeps the words`).toHaveValue(SEARCH_WORD);
  await expectShortState(list.getByText(STATE_LINES.searchFailed), "the failed search");
  await fresh([{ ...PAGE_READS, answer: "bare" }]);
  await gotoThreads(on, allList(seed.key));
  await expect.soft(list.getByText(STATE_LINES.olderBuild), `${at}: the older build`).toBeVisible();
  await expect.soft(retry(list), `${at}: the older build's Retry`).toBeVisible();
  await expectShortState(list.getByText(STATE_LINES.olderBuild), "the older build");

  // A failed read of Waiting on me: its line under every choice, and no count, never a 0 (ST-7a).
  await fresh([{ answer: "fail", path: /^\/api\/v1\/me\/replies$/ }]);
  await gotoThreads(on, allList(seed.key));
  for (const choice of ["all", "mine", "agents"] as const) {
    if (choice !== "all") await pressChoice(on, choice);
    await expect
      .soft(list.getByText(STATE_LINES.repliesFailed), `${at}: under ${CHOICES[choice]}`)
      .toBeVisible();
    await expect.soft(retry(list), `${at}: its Retry under ${CHOICES[choice]}`).toBeVisible();
  }
  await expect.soft(threadsCount(on), `${at}: the view row's count`).toHaveCount(0);
  if ((await barForm(on)) === "phone") await openPhoneOptions(on);
  await expect
    .soft(anyChoicePart(on, "waiting"), `${at}: Waiting on me's count`)
    .toHaveAccessibleName(CHOICES.waiting);

  // A failed login read: its line under every choice, no "Waiting on you" and no mark (ST-7b).
  await failLoginRead(on, seed.key);
  for (const choice of ["all", "mine", "agents"] as const) {
    await pressChoice(on, choice);
    await expect
      .soft(
        list.getByText(STATE_LINES.loginFailed),
        `${at}: the login's line under ${CHOICES[choice]}`
      )
      .toBeVisible();
  }
  await pressChoice(on, "all");
  await expect
    .soft(
      list.locator("[data-thread-state]").filter({ hasText: STATE_WORDS.waiting }),
      `${at}: "Waiting on you"`
    )
    .toHaveCount(0);
  await expect
    .soft(list.locator("[data-thread-mark]"), `${at}: a mark with no login`)
    .toHaveCount(0);

  // A failed mark read: its line with Retry, every row and both counts kept, no mark (ST-7c).
  await fresh([
    { answer: "fail", path: /^\/api\/v1\/me\/state$/ },
    { answer: "fail", path: /^\/api\/v1\/issues\/[^/]+\/events$/ },
  ]);
  await gotoThreads(on, allList(seed.key));
  await expect
    .soft(list.getByText(STATE_LINES.marksFailed), `${at}: the marks' line`)
    .toBeVisible();
  await expect.soft(retry(list), `${at}: the marks' Retry`).toBeVisible();
  await expect.soft(threadRows(on), `${at}: the rows on a failed mark read`).toHaveCount(PAGE_ROWS);
  await expect
    .soft(list.locator("[data-thread-mark]"), `${at}: a mark on a failed mark read`)
    .toHaveCount(0);
  await expect
    .soft(threadsCount(on), `${at}: the view row's count on a failed mark read`)
    .toContainText(String(seed.waiting.size));
  if ((await barForm(on)) === "phone") await openPhoneOptions(on);
  await expect
    .soft(anyChoicePart(on, "waiting"), `${at}: Waiting on me's count on a failed mark read`)
    .toHaveAccessibleName(new RegExp(`^${literal(CHOICES.waiting)} ${seed.waiting.size}$`));

  // A record loading, failed and missing (ST-2, ST-9, ST-10), each line in the card's frame under
  // its head band drawn empty (the layouts' `record-loading`, `record-failed`, `record-missing`).
  const inFrame = async (state: RecordState, line: string) => {
    await expect
      .soft(
        recordStateFrame(on, state).getByText(line),
        `${at}: the record ${state} stands in the card's frame`
      )
      .toBeVisible();
    await expectShortState(recordStateFrame(on, state).getByText(line), `the ${state} record`);
    return readStateFrame(on, state, line);
  };
  await fresh([{ answer: "hold", path: RECORD_READS }]);
  await gotoThreads(on, threadsPath(seed.key, far, { choice: "all" }));
  await expect
    .soft(recordColumn(on).getByText(STATE_LINES.recordLoading), `${at}: a record loading`)
    .toBeVisible();
  const loading = await inFrame("loading", STATE_LINES.recordLoading);
  await fresh([{ answer: "fail", path: RECORD_READS }]);
  await gotoThreads(on, threadsPath(seed.key, far, { choice: "all" }));
  await expect
    .soft(recordColumn(on).getByText(STATE_LINES.recordFailed), `${at}: a record failed`)
    .toBeVisible();
  await expect.soft(retry(recordColumn(on)), `${at}: a failed record's Retry`).toBeVisible();
  const failed = await inFrame("failed", STATE_LINES.recordFailed);
  await fresh([]);
  await gotoThreads(on, threadsPath(seed.key, randomUUID(), { choice: "all" }));
  await expect
    .soft(recordColumn(on).getByText(STATE_LINES.recordMissing), `${at}: a missing record`)
    .toBeVisible();
  await expect.soft(retry(recordColumn(on)), `${at}: a missing record's Retry`).toHaveCount(0);
  const missing = await inFrame("missing", STATE_LINES.recordMissing);

  // A search that matches nothing and filters that leave no row, each line with its own control
  // (ST-13, ST-14).
  await gotoThreads(on, allList(seed.key, { q: NO_MATCH_WORD }));
  await expect
    .soft(threadsEmpty(on).getByText(noMatchLine(NO_MATCH_WORD)), `${at}: the search's empty line`)
    .toBeVisible();
  await expect
    .soft(
      threadsEmpty(on).getByRole("button", { exact: true, name: CLEAR_SEARCH }),
      `${at}: Clear search`
    )
    .toBeVisible();
  await expectShortState(
    threadsEmpty(on).getByText(noMatchLine(NO_MATCH_WORD)),
    "the search's empty list"
  );
  await gotoThreads(on, allList(seed.key, { kind: "decision", state: "closed" }));
  await expect
    .soft(threadsEmpty(on).getByText(NO_FILTER_MATCH), `${at}: the filters' empty line`)
    .toBeVisible();
  await expect
    .soft(
      threadsEmpty(on).getByRole("button", { exact: true, name: CLEAR_FILTERS }),
      `${at}: Clear filters`
    )
    .toBeVisible();
  await expectShortState(threadsEmpty(on).getByText(NO_FILTER_MATCH), "the filters' empty list");

  // The frame a record draws once it comes, at this width and pointer: each line's head band is
  // as tall as its head and holds no word, and the line stands on its body's content edge, where
  // the record's root stands (the layouts' critic fault 8).
  await gotoThreads(on, threadsPath(seed.key, seed.order.comment, { choice: "all" }));
  await expect(recordHead(on), `${at}: the record the lines are held to`).toBeVisible();
  const record = await readRecordFrame(on);
  for (const [state, frame] of [
    ["loading", loading],
    ["failed", failed],
    ["missing", missing],
  ] as const) {
    if (frame === null) {
      expect
        .soft(frame, `${at}: the record ${state} draws its line in no card frame`)
        .not.toBeNull();
      continue;
    }
    expect.soft(frame.bandWords, `${at}: the record ${state}'s head band holds words`).toBe("");
    expect
      .soft(
        Math.abs(frame.band - record.band),
        `${at}: the ${state} frame's head band is ${frame.band} px, a record's ${record.band} px`
      )
      .toBeLessThanOrEqual(1);
    expect
      .soft(
        Math.abs(frame.edge - record.edge),
        `${at}: the ${state} line stands ${frame.edge} px in its frame, a record's root ${record.edge} px`
      )
      .toBeLessThanOrEqual(1);
  }
  await on.unrouteAll({ behavior: "ignoreErrors" });
  if (width <= 760) {
    // The same empty issue in Conversation still reserves the outline composer's floor.
    await gotoIssue(on, presetPath(empty, "conversation"));
    await expect(
      issueColumn(on).locator("[data-issue-body]"),
      `${at}: the outline control`
    ).toBeVisible();
    await expect(threadsView(on), `${at}: the outline control draws no Threads`).toHaveCount(0);
    await expect(composer(on), `${at}: the outline control keeps its composer`).toBeVisible();
    const column = await boxOf(issueColumn(on), `${at}: the outline control's column`);
    expect
      .soft(column.height, `${at}: Conversation keeps its viewport-height floor`)
      .toBeGreaterThanOrEqual(await on.evaluate(() => window.innerHeight));
  }
}

/** The names, keys and titles the views' seed writes, as words (`U7`): the data's own text that
 *  the view draws outside an entry's words. */
function viewsDataWords(seed: ViewsSeed): ReadonlySet<string> {
  const names = [
    READER,
    OTHER,
    ...[PLANNER, REVIEWER, ...NOTE_WRITERS].map((actor) => actor.origin?.session_title ?? ""),
    ...CHOOSER_NAMES,
    ...VIEW_PICTURES.map((picture) => picture.name),
    seed.key,
    seed.emptyKey,
    seed.agentsKey,
    seed.notesKey,
    seed.closedKey,
    "decision.md",
    "spec",
  ];
  return new Set(names.flatMap((name) => wordsIn(name)));
}

/**
 * The ten rows "the design: …" (plan lines 93-103), each titled as the plan words it so
 * `threads-faults.ts` finds it, with the two changes of plan v21's task text to the pinned design
 * (an opened record's unread dot between the avatar and the name; the ask card's avatar on an
 * agent's row); the state table's rows (plan lines 138-160), each "the state table: <state>,
 * <event>" in the table's words; and the case of the `PaneDivider` row (plan line 163). They read
 * the view only through the contract of `e2e/threads-design.ts`.
 */
test.describe("the design and its states", () => {
  // SLOW(>=2s): it writes 880 threads and the design's shapes, then reads the rows at six widths.
  test("the design: the list's rows (ROW-1 to ROW-17, LS-1 to LS-8, U1)", async ({
    browser,
    context,
    page,
  }) => {
    test.setTimeout(LARGEST_ROW_MS);
    const seed = await seedLargestIssue();
    const shapes = await seedDesignIssue();
    console.log(`seedDesignIssue: ${shapes.requests} requests`);
    await atEachWidth(R1_WIDTHS, (width) =>
      onPageAt({ browser, context, page }, width, (on) => expectListRows(on, seed, shapes, width))
    );
  });

  // SLOW(>=2s): it writes 880 threads, an 858-entry thread and the design's shapes, then opens
  // each shape's record at six widths.
  test("the design: the opened record (REC-1 to REC-19, U2 to U5, U9)", async ({
    browser,
    context,
    page,
  }) => {
    test.setTimeout(LONGEST_ROW_MS);
    const seed = await seedLargestIssue({ longThread: true });
    const longThread = seed.longThread;
    if (longThread === null) throw new Error("the seed wrote no 858-entry thread");
    const shapes = await seedDesignIssue();
    console.log(`seedDesignIssue: ${shapes.requests} requests`);
    await atEachWidth(R1_WIDTHS, (width) =>
      onPageAt({ browser, context, page }, width, (on) =>
        expectOpenedRecord(on, seed, longThread, shapes, width)
      )
    );
  });

  // SLOW(>=2s): it writes 880 threads, then reads the box and sends from it at six widths.
  test("the design: one box, its send at the right end of its line (BOX-1 to BOX-15)", async ({
    browser,
    context,
    page,
  }) => {
    test.setTimeout(LARGEST_ROW_MS);
    const seed = await seedLargestIssue();
    const posts = seed.threads
      .filter(
        (thread) =>
          thread.kind === "comment" && thread.authors[0] === READER && thread.id !== seed.order.post
      )
      .map((thread) => thread.id);
    await atEachWidth(R1_WIDTHS, (width) =>
      onPageAt({ browser, context, page }, width, (on) =>
        expectOneBox(on, seed, posts[R1_WIDTHS.indexOf(width)] ?? seed.order.post, width)
      )
    );
  });

  // SLOW(>=2s): it writes 880 threads for a two-digit Waiting on me count, then resizes a held reply.
  test("a pending inline reply survives a 1x1 viewport and restores usable Threads controls @phone", async ({
    browser,
    context,
    page,
  }) => {
    test.setTimeout(LARGEST_ROW_MS);
    // The small state seed has only three waiting threads. Two digits make the fitted narrow
    // bar cross the measured 600 px / 604.875 px boundary during the browser's 1x1 transient.
    const seed = await seedLargestIssue();
    expect(
      seed.waiting.size,
      "the seed has a two-digit Waiting on me count"
    ).toBeGreaterThanOrEqual(10);
    expect(seed.waiting.size, "the seed's Waiting on me count stays two digits").toBeLessThan(100);
    await onPageAt({ browser, context, page }, 390, async (on) => {
      await expectPointer(on, true);
      await gotoThreads(on, allList(seed.key));
      await expectRows(on, "All before the viewport transient");
      await openPhoneOptions(on);
      await expect(
        anyChoicePart(on, "waiting"),
        "the bar draws the seed's two-digit count"
      ).toHaveAccessibleName(new RegExp(`^${literal(CHOICES.waiting)} ${seed.waiting.size}$`));
      await on.keyboard.press("Escape");
      await expect(phoneOptions(on), "Thread options shuts").toHaveCount(0);

      const record = seed.order.comment;
      await gotoThreads(on, threadsPath(seed.key, record, { choice: "all" }));
      await recordEntry(on, record).getByRole("button", { exact: true, name: REPLY }).click();
      const inline = recordBox(on, record);
      const field = inline.getByRole("textbox", { exact: true, name: REPLY });
      const replying = inline.getByRole("button", { exact: true, name: "Replying…" });
      const words = "Keep this inline reply while the browser restores its viewport.";
      await expect(inline, "Reply opens the box under the same entry").toBeVisible();
      await field.fill(words);
      const path = `/api/v1/issues/${seed.key}/comments`;
      const gate = await gateRequests(on, "POST", new RegExp(`^${literal(path)}$`));
      try {
        await inline.getByRole("button", { exact: true, name: REPLY }).click();
        await expect.poll(gate.held, { message: "the comment POST is held" }).toBeGreaterThan(0);
        await expect(replying, "the inline reply is sending before the resize").toBeVisible();
        await expect(field, "the sending box holds its draft before the resize").toHaveValue(words);

        const phone = sizeAt(390);
        // A full-page capture produced a 1x1 viewport before the measured ControlRow loop. Mobile
        // emulation (the iphone project) keeps a viewport at least 4 px on a side.
        try {
          await on.setViewportSize({ height: 1, width: 1 });
          await nextFrames(on);
          const tiny = await on.evaluate(() => ({ height: innerHeight, width: innerWidth }));
          expect(tiny.width, "the transient viewport has a positive width").toBeGreaterThan(0);
          expect(tiny.height, "the transient viewport has a positive height").toBeGreaterThan(0);
          expect(
            Math.max(tiny.width, tiny.height),
            "the browser reaches a viewport of a few px, as the capture's was"
          ).toBeLessThanOrEqual(4);
        } finally {
          await on.setViewportSize(phone);
        }
        await nextFrames(on);
        expect(
          await on.evaluate(() => ({ height: innerHeight, width: innerWidth })),
          `the browser restores its ${phone.width}x${phone.height} viewport`
        ).toEqual(phone);
        await expect(
          threadsView(on),
          "Threads remains drawn after the viewport restores"
        ).toBeVisible();
        await expectAddress(on, threadsPath(seed.key, record), { choice: "all" });
        await expect(openedRecord(on), "the same comment remains open").toHaveAttribute(
          "data-thread-record",
          record
        );
        await expect(inline, "the box remains under the same entry").toBeVisible();
        await expect(recordTextboxes(on), "the record still has exactly one reply box").toHaveCount(
          1
        );
        await expect(footBox(on), "no second box appears at the foot").toHaveCount(0);
        await expect(field, "the same inline draft remains").toHaveValue(words);
        await expect(field, "the draft remains held while its POST is out").toBeDisabled();
        await expect(replying, "Replying remains drawn after restore").toBeVisible();
        await expect(replying, "the pending reply cannot be sent again").toBeDisabled();

        await threadOrderControl(on).click();
        await expect(
          threadOrderControl(on),
          "the record's order control still works"
        ).toHaveAccessibleName(`Thread order: ${SORT_ORDER.newest}`);
        await expect(field, "changing order retains the inline draft").toHaveValue(words);
        await expect(replying, "changing order retains the pending reply").toBeDisabled();
      } finally {
        gate.release();
      }
      await expect(inline, "the inline box closes once its held reply is sent").toHaveCount(0);
      await expect(
        openedRecord(on).getByText(words, { exact: true }),
        "the reply reaches its thread"
      ).toBeVisible();
      await stripControl(on, BACK_TO_LIST).click();
      await expectRows(on, "the list after restoring the viewport");
      await pressChoice(on, "mine");
      await expectAddress(on, threadsPath(seed.key), { choice: "mine" });
      await expectRows(on, "the bar's Mine control still works");
    });
  });

  // SLOW(>=2s): it writes 880 threads and lists the chooser's agents, then reads New thread at
  // six widths, two of its states in contexts of their own.
  test("the design: New thread at the list's head and its chooser's states (NEW-1 to NEW-19)", async ({
    browser,
    context,
    page,
  }) => {
    test.setTimeout(LARGEST_ROW_MS);
    const seed = await seedLargestIssue({ chooserAuthor: true });
    await seedChooserAgents();
    await atEachWidth(R1_WIDTHS, (width) =>
      onPageAt({ browser, context, page }, width, (on) => expectNewThread(on, browser, seed, width))
    );
  });

  // SLOW(>=2s): it writes 880 threads, then pages through them at six widths.
  test("the design: pages of 20 with the shared Pager and its count (PG-1 to PG-8)", async ({
    browser,
    context,
    page,
  }) => {
    test.setTimeout(LARGEST_ROW_MS);
    const seed = await seedLargestIssue();
    await atEachWidth(R1_WIDTHS, (width) =>
      onPageAt({ browser, context, page }, width, (on) => expectPages(on, seed, width))
    );
  });

  // SLOW(>=2s): it writes 880 threads, then reads the switch and the address at six widths.
  test("the design: the four choices in the bar's switch, kept in the address (CH-1 to CH-10)", async ({
    browser,
    context,
    page,
  }) => {
    test.setTimeout(LARGEST_ROW_MS);
    const seed = await seedLargestIssue();
    await atEachWidth(R1_WIDTHS, (width) =>
      onPageAt({ browser, context, page }, width, (on) => expectChoices(on, seed, width))
    );
  });

  // SLOW(>=2s): it writes 880 threads and the design's shapes, then reads the phone's column.
  test("the design: the phone (PH-1 to PH-10) @phone", async ({ browser, context, page }) => {
    test.setTimeout(LARGEST_ROW_MS);
    const seed = await seedLargestIssue();
    const shapes = await seedDesignIssue();
    await onPageAt({ browser, context, page }, 390, async (on) => {
      await expectPointer(on, true);

      // One column at a time: the list, then the record in its place (PH-1).
      await gotoThreads(on, allList(seed.key));
      await expectRows(on, "All at 390 px");
      await expect.soft(recordColumn(on), "no record column beside the list").toHaveCount(0);
      await assertPageFits(on);
      const [first] = await drawnRowIds(on);
      if (first === undefined) throw new Error("the list draws no row to open");
      await threadRow(on, first).getByRole("link").click();
      await expect(openedRecord(on), "the row opens its record").toBeVisible();
      await expect.soft(threadsList(on), "the list beside the record").toBeHidden();

      // "Back to the list" pinned (PH-4).
      await gotoThreads(on, threadsPath(seed.key, seed.longNote, { choice: "all" }));
      await openedRecord(on).getByText("Paragraph 60 of the long note.").scrollIntoViewIfNeeded();
      await expect
        .soft(stripControl(on, BACK_TO_LIST), "Back to the list at the record's foot")
        .toBeInViewport();
      await assertPageFits(on);

      // Threads' controls in one bar; the search in the choice's place with "Close search" after
      // it, New thread and Thread options staying, the focus back on Search threads (PH-2).
      await gotoThreads(on, allList(seed.key));
      await expect.soft(phoneBar(on), "the phone's one bar").toBeVisible();
      await expect.soft(choiceSwitch(on), "the switch out of the bar").toBeHidden();
      const middles: number[] = [];
      for (const part of [
        phoneChoice(on),
        phoneControl(on, SEARCH_THREADS),
        phoneControl(on, THREAD_OPTIONS),
        phoneControl(on, NEW_THREAD),
      ]) {
        const box = await boxOf(part, "a part of the phone's bar");
        middles.push(box.y + box.height / 2);
      }
      expect
        .soft(Math.max(...middles) - Math.min(...middles), "the phone's bar on one line")
        .toBeLessThanOrEqual(2);
      await phoneControl(on, SEARCH_THREADS).click();
      await expect.soft(searchBox(on), "the open search box").toBeVisible();
      await expect.soft(phoneChoice(on), "the box in the choice's place").toBeHidden();
      await expect.soft(phoneControl(on, NEW_THREAD), "New thread stays").toBeVisible();
      await expect.soft(phoneControl(on, THREAD_OPTIONS), "Thread options stays").toBeVisible();
      await phoneControl(on, CLOSE_SEARCH).click();
      await expect.soft(phoneChoice(on), "the choice back").toBeVisible();
      await expect
        .soft(phoneControl(on, SEARCH_THREADS), "the focus on Search threads")
        .toBeFocused();

      // 36 px controls under the coarse pointer (U8, PH-7), and the named indent (PH-9).
      const next = threadsPager(on).getByRole("button", { exact: true, name: NEXT_PAGE });
      const nextBox = await boxOf(next, "the Pager's Next");
      expect
        .soft(
          Math.abs(nextBox.height - CONTROL_HEIGHT.coarse),
          `the Pager's Next is ${nextBox.height} px`
        )
        .toBeLessThanOrEqual(1);
      await gotoThreads(on, threadsPath(shapes.key, shapes.records.crowded, { choice: "all" }));
      await expect(openedRecord(on), "the crowded post opens").toBeVisible();
      const fold = await boxOf(foldControl(on), "the fold");
      expect
        .soft(Math.abs(fold.height - CONTROL_HEIGHT.coarse), `the fold is ${fold.height} px`)
        .toBeLessThanOrEqual(1);
      await foldControl(on).click();
      await expect(
        recordEntry(on, shapes.records.crowdedParent),
        "every reply shows"
      ).toBeVisible();
      for (const [name, part] of [
        [
          "an entry's Reply",
          recordEntry(on, shapes.records.crowdedParent)
            .getByRole("button", { exact: true, name: REPLY })
            .first(),
        ],
        ["the box's send", footSend(on)],
      ] as const) {
        const box = await boxOf(part, name);
        expect
          .soft(Math.abs(box.height - CONTROL_HEIGHT.coarse), `${name} is ${box.height} px`)
          .toBeLessThanOrEqual(1);
      }
      const entries = await readEntries(on);
      const indent =
        (entries.find((entry) => entry.id === shapes.records.crowdedNested)?.avatar?.left ?? 0) -
        (entries.find((entry) => entry.id === shapes.records.crowdedParent)?.avatar?.left ?? 0);
      expect
        .soft(Math.abs(indent - NAMED_INDENT), `a reply stands ${indent} px in from its entry`)
        .toBeLessThanOrEqual(1);
      await assertPageFits(on);
    });
  });

  // SLOW(>=2s): it writes 880 threads and an empty issue, then forces each state at six widths,
  // opening a record at each to hold a record's lines to its frame.
  test("the design: the empty, loading and failed states (ST-1 to ST-15)", async ({
    browser,
    context,
    page,
  }) => {
    test.setTimeout(LARGEST_ROW_MS);
    const seed = await seedLargestIssue();
    const empty = await seedEmptyIssue();
    const far = sortThreads(seed.threads, "activity", "oldest")[0]?.id;
    if (far === undefined) throw new Error("the largest issue holds no thread");
    await atEachWidth(R1_WIDTHS, (width) =>
      onPageAt({ browser, context, page }, width, (on) =>
        expectStates(on, seed, empty.key, far, width)
      )
    );
  });

  // SLOW(>=2s): each case seeds two issues, reads their rows and heads, and loads both lists cold.
  test.describe("the design: deleted text and changed text are told apart on the row and in the head (GONE-1, TEXT-4)", () => {
    for (const width of [1440, 390]) {
      const tags = width < 768 ? " @phone" : "";
      test(`${width} px${tags}`, async ({ browser, context, page }) => {
        const seed = await seedGoneAndChanged();
        console.log(`seedGoneAndChanged: ${seed.requests} requests`);
        const opened = await threadsPageAt(
          { browser, context, page },
          test.info(),
          width,
          width < 768
        );
        const on = opened.page;
        try {
          // On the row: "On deleted text" for the one, not for the other (GONE-1, ROW-2).
          await gotoThreads(on, allList(seed.key));
          await expectRows(on, "the two comments on text");
          const rows = new Map((await readRows(on)).map((row) => [row.id, row]));
          expect
            .soft(rows.get(seed.deleted)?.state?.text ?? "", "the deleted text's row")
            .toBe(STATE_WORDS.deleted);
          expect
            .soft(rows.get(seed.changed)?.state?.text ?? "", "the changed text's row")
            .not.toBe(STATE_WORDS.deleted);

          // In the head: "On deleted text" and no "Open in document" (GONE-1, GONE-3).
          await gotoThreads(on, threadsPath(seed.key, seed.deleted, { choice: "all" }));
          await expect(openedRecord(on), "the deleted text's record").toBeVisible();
          await expect
            .soft(headState(recordHead(on)), "the deleted text's head")
            .toHaveText(STATE_WORDS.deleted);
          await expect
            .soft(
              openedRecord(on)
                .getByRole("link", { name: OPEN_IN_DOCUMENT })
                .or(openedRecord(on).getByRole("button", { name: OPEN_IN_DOCUMENT })),
              "the deleted text's Open in document"
            )
            .toHaveCount(0);

          // "Text changed" with "View original text" (TEXT-4).
          await gotoThreads(on, threadsPath(seed.key, seed.changed, { choice: "all" }));
          await expect(openedRecord(on), "the changed text's record").toBeVisible();
          await expect
            .soft(openedRecord(on).getByText(TEXT_CHANGED, { exact: true }), "Text changed")
            .toBeVisible();
          await expect
            .soft(
              openedRecord(on).getByRole("link", { exact: true, name: VIEW_ORIGINAL_TEXT }),
              "View original text"
            )
            .toBeVisible();
        } finally {
          // The cold loads run with no other page of the reader's open. A page left on the
          // changed record marks its thread read once its newest reply has shown for a second
          // (`useMarkThreadRead`, `PUT /api/v1/me/threads/{id}/read`), and that mark's
          // `user_thread_state.updated` reads `me/replies` again in every page the reader has
          // open, so a cold list loaded beside it counts reads the plain list's load never meets.
          // Where the project's own page is the one asked for, `opened.close` shuts nothing, so
          // the page itself is shut here.
          await on.close();
          await opened.close();
        }

        // The list's requests are those of the same page with no anchored thread.
        const ready = async (cold: Page) => {
          await expectRows(cold, "a cold list");
        };
        const anchored = await coldLoad(browser, allList(seed.key), ready, width);
        const plain = await coldLoad(browser, allList(seed.plainKey), ready, width);
        console.log(
          `at ${width} px: anchored ${JSON.stringify(anchored.byRoute)}, plain ${JSON.stringify(plain.byRoute)}`
        );
        expect
          .soft(anchored.byRoute, "the list's reads beside the plain list's")
          .toEqual(plain.byRoute);
        expect.soft(anchored.perThread, "a read for each anchored row").toEqual([]);
      });
    }
  });

  // SLOW(>=2s): each case seeds the views' issues and reads the words of all 73 views.
  test.describe("the design: every word comes from page-words-threads.ts (U7)", () => {
    for (const width of R1_WIDTHS) {
      const tags = width < 768 ? " @phone" : "";
      test(`${width} px${tags}`, async ({ browser, context, page }) => {
        test.setTimeout(LARGEST_ROW_MS);
        const seed = await seedViews();
        const data = viewsDataWords(seed);
        const declared = new Set(DECLARED_WORDS);
        await onPageAt({ browser, context, page }, width, async (on) => {
          for (const view of THREADS_VIEWS) {
            await test.step(`${view.name} at ${width} px`, async () => {
              const drawn = await showView(on, view, seed, width).then(
                () => true,
                (error: unknown) => {
                  expect.soft(String(error), `${view.name} at ${width} px is drawn`).toBe("");
                  return false;
                }
              );
              if (!drawn) return;
              const undeclared = (await viewWords(on))
                .flatMap((text) => wordsIn(text))
                .filter((word) => !declared.has(word) && !/^\d+$/.test(word) && !data.has(word));
              expect
                .soft(
                  [...new Set(undeclared)],
                  `${view.name} at ${width} px: words not in the words file`
                )
                .toEqual([]);
              await view.undo?.(on);
            });
          }
        });
      });
    }
  });

  // SLOW(>=2s): it seeds the state table's issue, then lands another person's reply in a record.
  test("the state table: a record open, Oldest first, another person's reply lands", async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    const record = seed.records.ordered;
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    await watchReadMarks(page);
    await page.clock.install();
    await gotoThreads(page, allList(seed.key));
    await expectRows(page, "All");
    await pauseClock(page);
    // The record's newest reply stands on screen from its first frame, so the clock creeps no
    // further than 900 ms past the pause, short of the 1 s that would mark the thread read.
    const until = (await pageNow(page)) + 900;
    await threadRow(page, record).getByRole("link").click();
    await creepClock(page, until, async () => {
      await expect(footBox(page), "the record opens with its box").toBeVisible({ timeout: 250 });
    });
    const field = footBox(page).getByRole("textbox", { exact: true, name: REPLY });
    await field.fill(DRAFT);
    await page.evaluate(() => {
      const marked = window as Window & { threadsNoReload?: boolean };
      marked.threadsNoReload = true;
    });
    const landed = await createComment(
      seed.key,
      { body: "Another person's reply lands in the open record.", reply_to: record },
      { login: OTHER }
    );
    await creepClock(page, until, async () => {
      await expect(recordEntry(page, landed.id), "the reply is drawn").toBeVisible({
        timeout: 250,
      });
    });
    const entries = await readEntries(page);
    const root = entries.findIndex((entry) => entry.id === record);
    const reply = entries.findIndex((entry) => entry.id === landed.id);
    expect(reply, "the reply stands under the entry it answers").toBeGreaterThan(root);
    expect(entries[reply]?.depth ?? 0, "the reply's depth").toBe((entries[root]?.depth ?? 0) + 1);
    expect(
      await page.evaluate(() => (window as Window & { threadsNoReload?: boolean }).threadsNoReload),
      "the page did not reload"
    ).toBe(true);
    await expect(field, "the box keeps its draft").toHaveValue(DRAFT);
    expect((await readLog(page)).marks, "the record is not marked read yet").toEqual([]);
    await stripControl(page, BACK_TO_LIST).click();
    await page.clock.resume();
    await expect(threadRows(page).first(), "the row moves to the top").toHaveAttribute(
      "data-thread-row",
      record
    );
    await expect(
      threadRow(page, record).locator("[data-thread-mark]"),
      "with its mark"
    ).toBeVisible();
  });

  // SLOW(>=2s): it seeds the state table's issue, then lands a reply below the screen.
  test("the state table: a record open, the newest reply below the screen, the reply lands", async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    await gotoThreads(page, threadsPath(seed.key, seed.records.long, { choice: "all" }));
    await expect(openedRecord(page), "the long post opens").toBeVisible();
    const paragraph = openedRecord(page).getByText("Paragraph 3 of the long note.");
    const before = await boxOf(paragraph, "the third paragraph");
    const landed = await createComment(
      seed.key,
      { body: "A reply that lands below the screen.", reply_to: seed.records.long },
      { login: OTHER }
    );
    await expect(threadJump(page), "the jump to the newest reply shows").toBeVisible();
    const after = await boxOf(paragraph, "the third paragraph after the reply");
    expect(Math.abs(after.y - before.y), "the record does not jump").toBeLessThanOrEqual(1);
    await threadJump(page).click();
    await expect(
      recordEntry(page, landed.id),
      "the jump brings the reply into view"
    ).toBeInViewport();
  });

  // SLOW(>=2s): it seeds the state table's issue, then opens a fold.
  test('the state table: a thread folded (more than two replies), a press on "Show N earlier replies"', async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    await gotoThreads(page, threadsPath(seed.key, seed.records.folded, { choice: "all" }));
    await expect(foldControl(page), "the fold over the five earlier replies").toHaveAccessibleName(
      "Show 5 earlier replies"
    );
    await expect(recordEntries(page), "the root and the two newest replies").toHaveCount(3);
    await foldControl(page).click();
    await expect(recordEntries(page), "every reply shows").toHaveCount(8);
    await expect(
      openedRecord(page).getByRole("button", { exact: true, name: SHOW_FEWER }),
      "the control reads Show fewer replies"
    ).toBeVisible();
  });

  // SLOW(>=2s): it seeds the state table's issue, then turns a record's order.
  test("the state table: Oldest first, a press on the order control", async ({ context, page }) => {
    const seed = await seedStateIssue();
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    await gotoThreads(page, threadsPath(seed.key, seed.records.ordered, { choice: "all" }));
    expect(await replyOrder(page, footBox(page)), "Oldest first").toEqual([
      "reply 1",
      "reply 2",
      "reply 3",
      "box",
    ]);
    await threadOrderControl(page).click();
    expect(
      await replyOrder(page, footBox(page)),
      "Newest first, the box next to the newest reply"
    ).toEqual(["box", "reply 3", "reply 2", "reply 1"]);
  });

  // SLOW(>=2s): it seeds the state table's issue, then reads the read mark on the page's clock.
  test("the state table: a record whose newest reply comes into view, it stays three-quarters on screen for 1 s", async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    await watchReadMarks(page);
    await page.clock.install();
    await gotoThreads(page, allList(seed.key));
    await expectRows(page, "All");
    await pauseClock(page);

    // Opens `id` and answers when, on the page's clock, its newest entry first stood
    // three-quarters on screen.
    const openUntilSeen = async (id: string): Promise<number> => {
      const until = (await pageNow(page)) + 500;
      await threadRow(page, id).getByRole("link").click();
      const newest = recordEntries(page).last();
      await creepClock(page, until, async () => {
        await expect(newest, "the newest entry on screen").toBeInViewport({
          ratio: 0.75,
          timeout: 250,
        });
      });
      const newestId = (await newest.getAttribute("data-thread-entry")) ?? "";
      // The log holds a moment the page already lived, which the wait above saw, so one read
      // of it is settled.
      const seen = (await readLog(page)).seen[newestId];
      if (seen === undefined) throw new Error(`the newest entry ${newestId} was never seen`);
      return seen;
    };

    // Under 1 s on screen sends nothing.
    const brief = await openUntilSeen(seed.records.ordered);
    await page.clock.runFor(Math.max(0, brief + 600 - (await pageNow(page))));
    await stripControl(page, BACK_TO_LIST).click();
    await expectRows(page, "All after a brief look");
    await page.clock.runFor(2_000);
    expect((await readLog(page)).marks, "less than 1 s on screen sends no read mark").toEqual([]);

    // One second sends one, once.
    const seen = await openUntilSeen(seed.records.waiting);
    await page.clock.runFor(Math.max(0, seen + 900 - (await pageNow(page))));
    expect((await readLog(page)).marks, "900 ms on screen").toEqual([]);
    await page.clock.runFor(200);
    const marks = (await readLog(page)).marks;
    expect(
      marks.map((mark) => mark.id),
      "one read mark for the thread"
    ).toEqual([seed.records.waiting]);
    expect(
      (marks[0]?.at ?? 0) - seen,
      "the read mark goes 1 s after the reply came into view"
    ).toBeGreaterThanOrEqual(1_000);
    await page.clock.runFor(3_000);
    expect((await readLog(page)).marks, "the read mark goes once").toHaveLength(1);

    // The row's mark goes.
    await page.clock.resume();
    await stripControl(page, BACK_TO_LIST).click();
    await expectRows(page, "All after the read mark");
    await expect(
      threadRow(page, seed.records.waiting).locator("[data-thread-mark]"),
      "the row's mark goes"
    ).toHaveCount(0);
  });

  // SLOW(>=2s): it seeds the state table's issue, then replies in a row of Waiting on me.
  test("the state table: Waiting on me with a row, the reader replies in that thread", async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    await gotoThreads(page, threadsPath(seed.key, undefined, { choice: "waiting" }));
    await expectRows(page, "Waiting on me");
    const count = (await drawnRowIds(page)).length;
    await expect(choicePart(page, "waiting"), "Waiting on me's count").toHaveAccessibleName(
      `${CHOICES.waiting} ${count}`
    );
    await threadRow(page, seed.records.waiting).getByRole("link").click();
    await expect(openedRecord(page), "the row opens").toBeVisible();
    const sent = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/issues/${seed.key}/messages`
    );
    await footBox(page).getByRole("textbox", { exact: true, name: REPLY }).fill("Thank you.");
    await footSend(page).click();
    expect((await sent).status(), "the reply is sent").toBe(201);
    await stripControl(page, BACK_TO_LIST).click();
    await expect(threadRow(page, seed.records.waiting), "the row leaves Waiting on me").toHaveCount(
      0
    );
    await expect(choicePart(page, "waiting"), "its count drops by one").toHaveAccessibleName(
      count - 1 === 0 ? CHOICES.waiting : `${CHOICES.waiting} ${count - 1}`
    );
  });

  // SLOW(>=2s): it seeds the state table's issue, then replies in a thread between agents.
  test("the state table: Agents, a thread open, a person replies", async ({ context, page }) => {
    const seed = await seedStateIssue();
    const record = seed.records.between;
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    await gotoThreads(page, threadsPath(seed.key, record, { choice: "agents" }));
    await expect(openedRecord(page), "the thread between agents opens").toBeVisible();
    const sent = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/issues/${seed.key}/messages`
    );
    await footBox(page).getByRole("textbox", { exact: true, name: REPLY }).fill("I read it.");
    await footSend(page).click();
    expect((await sent).status(), "the reply is sent").toBe(201);
    await expectAddress(page, `/issues/${seed.key}/threads/${record}`, { choice: "all" });
    await expect(openedRecord(page), "the record stays open").toHaveAttribute(
      "data-thread-record",
      record
    );
  });

  // SLOW(>=2s): it seeds the state table's issue, then lands a write on page 1 from page 2.
  test("the state table: All on page 2, a write lands in a thread on page 1", async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    const sockets = watchLiveSockets(page);
    await gotoThreads(page, allList(seed.key));
    await expectRows(page, "All");
    const pageOne = await drawnRowIds(page);
    const moved = pageOne[4];
    if (moved === undefined) throw new Error("page 1 holds fewer than five rows");
    const all = seed.threads.length;
    const pager = threadsPager(page);
    await pager.getByRole("button", { exact: true, name: NEXT_PAGE }).click();
    await expect(pager.getByText(PAGER_COUNT), "page 2").toHaveText(`Threads 21–${all} of ${all}`);
    const pageTwo = await drawnRowIds(page);
    const heard = sockets.received.length;
    await createMessage(
      seed.key,
      { body: "A write lands on page 1.", in_reply_to: moved },
      { login: OTHER }
    );
    await expect
      .poll(() => sockets.received.length, { message: "the page hears the write" })
      .toBeGreaterThan(heard);
    await nextFrames(page);
    expect(await drawnRowIds(page), "page 2 stays as it is").toEqual(pageTwo);
    await expect(pager.getByText(PAGER_COUNT), "the count holds").toHaveText(
      `Threads 21–${all} of ${all}`
    );
    await pager.getByRole("button", { exact: true, name: PREVIOUS_PAGE }).click();
    await expect(threadRows(page).first(), "on page 1 the thread moves to the top").toHaveAttribute(
      "data-thread-row",
      moved
    );
    await expect(
      threadRow(page, moved).locator("[data-thread-mark]"),
      "with its mark"
    ).toBeVisible();
  });

  // SLOW(>=2s): it seeds the state table's issue, then holds the registry's read and lets it go.
  test("the state table: New thread open, the registry read out, the read answers", async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    await seedChooserAgents();
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    const gate = await gateRequests(page, "GET", /^\/api\/v1\/agents$/);
    try {
      await gotoThreads(page, allList(seed.key));
      await newThreadButton(page).click();
      await expect(page.getByText(STATE_LINES.agentsLoading), "Loading agents…").toBeVisible();
    } finally {
      gate.release();
    }
    await expect(chooserOption(page, CHOOSER_AGENTS.architect.name), "the options").toBeVisible();
    await expect(page.getByText(STATE_LINES.agentsLoading), "the loading line goes").toHaveCount(0);
    await expect(chooserSearch(page), "the caret in the search").toBeFocused();
  });

  // SLOW(>=2s): it seeds the state table's issue, then runs the page's clock to the 15 s read.
  test("the state table: New thread, the list open, the 15 s registry read answers with new last_seen times", async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    await seedChooserAgents({ architect: 5_000, builder: 4_000, checker: 3_000, quiet: 2_000 });
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    await page.clock.install();
    await gotoThreads(page, allList(seed.key));
    await newThreadButton(page).click();
    await expect(chooserOption(page, CHOOSER_AGENTS.architect.name), "the options").toBeVisible();
    const highlighted = () =>
      settledValue("the highlighted option", () =>
        chooserSearch(page).getAttribute("aria-activedescendant")
      );
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("ArrowDown");
    // Each option read through its role: its name, its address and whether it is chosen.
    const before = await chooserOptions(page);
    const active = await highlighted();
    expect(active, "an option is highlighted").not.toBeNull();
    await seedChooserAgents({ architect: 60_000, builder: 1_000, checker: 30_000, quiet: 500 });
    // Dispatch's copy of the listener's sessions is up to 5 s old, newest heartbeat first: the
    // read the clock runs to answers with the new times once Dispatch lists the builder (seen 1 s
    // ago now) before the checker (30 s ago), which it listed first while their times were old.
    await expect
      .poll(
        async () => {
          const listed = await listedSessions();
          return (
            listed.indexOf(CHOOSER_AGENTS.builder.id) < listed.indexOf(CHOOSER_AGENTS.checker.id)
          );
        },
        { message: "Dispatch lists the new last_seen times" }
      )
      .toBe(true);
    const read = page.waitForResponse(
      (response) => new URL(response.url()).pathname === "/api/v1/agents"
    );
    await page.clock.runFor(15_000);
    await read;
    await page.clock.runFor(1);
    expect(await chooserOptions(page), "no option moves").toEqual(before);
    expect(await highlighted(), "the highlighted option stays highlighted").toBe(active);
  });

  // SLOW(>=2s): it seeds the state table's issue, then sends a new thread with its send held.
  test("the state table: New thread, an agent chosen, words typed, Send", async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    await seedChooserAgents();
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    await gotoThreads(page, allList(seed.key));
    await newThreadButton(page).click();
    await chooseAgent(page, CHOOSER_AGENTS.builder.name);
    await writeMessage(page, "Start the copies after the checks.");
    const gate = await gateRequests(
      page,
      "POST",
      new RegExp(`^/api/v1/issues/${seed.key}/messages$`)
    );
    try {
      await newThreadPanel(page).getByRole("button", { exact: true, name: SEND }).click();
      await expect(newThreadPanel(page).getByText(STATE_LINES.sending), "Sending…").toBeVisible();
    } finally {
      gate.release();
    }
    await expect(page, "the new thread opens").toHaveURL(
      new RegExp(`/issues/${seed.key}/threads/[0-9a-f-]{36}`)
    );
    const id = new URL(page.url()).pathname.split("/").at(-1) ?? "";
    await stripControl(page, BACK_TO_LIST).click();
    await expect(threadRows(page).first(), "the first row of All").toHaveAttribute(
      "data-thread-row",
      id
    );
    await pressChoice(page, "mine");
    await expect(threadRows(page).first(), "the first row of Mine").toHaveAttribute(
      "data-thread-row",
      id
    );
  });

  // SLOW(>=2s): it seeds the state table's issue, then refuses New thread's send.
  test("the state table: New thread, Send is refused", async ({ context, page }) => {
    const seed = await seedStateIssue();
    await seedChooserAgents();
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    await installFaults(page, [
      { answer: "refuse", method: "POST", path: /^\/api\/v1\/issues\/[^/]+\/messages$/ },
    ]);
    await gotoThreads(page, allList(seed.key));
    await newThreadButton(page).click();
    await chooseAgent(page, CHOOSER_AGENTS.builder.name);
    const words = "Start the copies after the checks.";
    await writeMessage(page, words);
    await newThreadPanel(page).getByRole("button", { exact: true, name: SEND }).click();
    await expect(
      newThreadPanel(page).getByText(STATE_LINES.messageRefused),
      "the refusal"
    ).toBeVisible();
    await expect(
      newThreadPanel(page).getByRole("button", { exact: true, name: RETRY }),
      "its Retry"
    ).toBeVisible();
    await expect(
      newThreadPanel(page).getByRole("textbox", { exact: true, name: MESSAGE }),
      "the words stay"
    ).toHaveValue(words);
  });

  // SLOW(>=2s): it seeds the state table's issue, then refuses the registry's reads.
  test("the state table: New thread, the registry read fails, —", async ({ context, page }) => {
    const seed = await seedStateIssue();
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    let reads = 0;
    page.on("request", (request) => {
      if (new URL(request.url()).pathname === "/api/v1/agents") reads += 1;
    });
    await installFaults(page, [{ answer: "fail", path: /^\/api\/v1\/agents$/ }]);
    await page.clock.install();
    await gotoThreads(page, allList(seed.key));
    await newThreadButton(page).click();
    await expect(
      page.getByText(STATE_LINES.agentsFailed),
      "Could not load the agents."
    ).toBeVisible();
    const before = reads;
    await page.clock.runFor(15_000);
    await expect
      .poll(() => reads, { message: "the next read tries again" })
      .toBeGreaterThan(before);
  });

  // SLOW(>=2s): it seeds the state table's issue, then drags, reloads and resets the divider.
  test("the state table: the split (a column of 1,304 px or more), the reader drags the divider", async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(2560));
    await gotoThreads(page, threadsPath(seed.key, seed.records.ordered, { choice: "all" }));
    await expect(openedRecord(page), "the record opens beside the list").toBeVisible();
    const widths = () => settledValue("the list's and the record's widths", () => readWidths(page));
    const drag = async (to: number) => {
      const divider = await boxOf(threadsDivider(page), "the divider");
      const middle = divider.y + divider.height / 2;
      await page.mouse.move(divider.x + divider.width / 2, middle);
      await page.mouse.down();
      await page.mouse.move(to, middle, { steps: 8 });
      await page.mouse.up();
    };
    const start = await widths();
    const startList = start.list?.width ?? 0;
    expect(
      Math.abs(startList - LIST_DEFAULT),
      `the list's default, ${startList} px`
    ).toBeLessThanOrEqual(2);
    const divider = await boxOf(threadsDivider(page), "the divider");
    await drag(divider.x + divider.width / 2 + 200);
    const dragged = await widths();
    expect(
      Math.abs((dragged.list?.width ?? 0) - startList - 200),
      "the list takes the new width"
    ).toBeLessThanOrEqual(4);
    expect(dragged.record?.width ?? 0, "the record takes the rest").toBeGreaterThanOrEqual(
      RECORD_FLOOR
    );
    await drag(sizeAt(2560).width);
    expect((await widths()).record?.width ?? 0, "the record's floor").toBeGreaterThanOrEqual(
      RECORD_FLOOR - 1
    );
    await drag(divider.x + divider.width / 2 + 200);
    const kept = (await widths()).list?.width ?? 0;
    await page.reload();
    await expect(openedRecord(page), "the record after a reload").toBeVisible();
    expect(
      Math.abs(((await widths()).list?.width ?? 0) - kept),
      "a reload keeps the width"
    ).toBeLessThanOrEqual(1);
    await threadsDivider(page).dblclick();
    await expect
      .poll(async () => Math.round((await readWidths(page)).list?.width ?? 0), {
        message: "a double-click resets the width",
      })
      .toBe(Math.round(startList));
  });

  // SLOW(>=2s): it seeds the state table's issue, then steps through two pages by Next thread.
  test('the state table: one column (a column under 1,304 px), a record open, "Next thread"', async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    const pager = threadsPager(page);
    await gotoThreads(page, allList(seed.key));
    await expectRows(page, "All");
    const pageOne = await drawnRowIds(page);
    await pager.getByRole("button", { exact: true, name: NEXT_PAGE }).click();
    await expect(pager.getByText(PAGER_COUNT), "page 2").toHaveText(/^Threads 21–/);
    const pageTwo = await drawnRowIds(page);
    expect(pageOne, "page 1 is whole").toHaveLength(PAGE_ROWS);
    expect(pageTwo.length, "page 2 holds more than one row").toBeGreaterThan(1);
    const [first = "", second = ""] = pageOne;
    const lastOfOne = pageOne.at(-1) ?? "";
    const [firstOfTwo = ""] = pageTwo;
    const end = pageTwo.at(-1) ?? "";
    for (const [from, to, where] of [
      [first, second, "the next row of the page"],
      [lastOfOne, firstOfTwo, "at the page's last row, the next page's first"],
    ] as const) {
      await gotoThreads(page, allList(seed.key));
      await threadRow(page, from).getByRole("link").click();
      await expect(openedRecord(page), `the row ${from} opens`).toHaveAttribute(
        "data-thread-record",
        from
      );
      await stripControl(page, NEXT_THREAD).click();
      await expect(openedRecord(page), where).toHaveAttribute("data-thread-record", to);
      await expect(threadsList(page), "in the record's place").toBeHidden();
    }
    await gotoThreads(page, allList(seed.key));
    await pager.getByRole("button", { exact: true, name: NEXT_PAGE }).click();
    await threadRow(page, end).getByRole("link").click();
    await expect(openedRecord(page), "the list's last row opens").toHaveAttribute(
      "data-thread-record",
      end
    );
    await expect(
      stripControl(page, NEXT_THREAD),
      "at the list's end Next thread is off"
    ).toBeDisabled();
  });

  // SLOW(>=2s): it seeds the state table's issue, then walks a searched, filtered, sorted list.
  test('the state table: one column, a list with a search, a filter and a sort that are not the defaults (q, Kind, Sort by Started, Oldest first), a row\'s press, then "Previous thread", then "Next thread", then "Back to the list"; then a row reached by j and opened by Enter, then Escape', async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    const listPath = `/issues/${seed.key}/threads`;
    const kept = {
      choice: "all",
      kind: "note",
      order: "oldest",
      q: SEARCH_WORD,
      sort: "started",
    } as const;
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    await gotoThreads(page, threadsPath(seed.key, undefined, kept));
    await expectRows(page, "the searched, filtered, sorted list");
    const rows = await drawnRowIds(page);
    expect(rows, "the list holds the searched notes, oldest first").toEqual([...seed.searched]);
    const [first = "", second = ""] = rows;
    const opened = async (id: string, where: string) => {
      await expect(openedRecord(page), where).toHaveAttribute("data-thread-record", id);
      await expectAddress(page, `${listPath}/${id}`, kept);
    };
    await threadRow(page, second).getByRole("link").click();
    await opened(second, "the row's press opens its record");
    await stripControl(page, PREVIOUS_THREAD).click();
    await opened(first, "Previous thread opens its neighbour");
    await stripControl(page, NEXT_THREAD).click();
    await opened(second, "Next thread opens its neighbour");
    await stripControl(page, BACK_TO_LIST).click();
    await expectAddress(page, listPath, kept);
    await expectCount(page, rows.length, "Back to the list");
    await threadRow(page, first).getByRole("link").focus();
    await page.keyboard.press("j");
    const reached = await settledValue("the row j reached", () =>
      page.evaluate(
        () =>
          document.activeElement?.closest("[data-thread-row]")?.getAttribute("data-thread-row") ??
          ""
      )
    );
    expect(reached, "j moves to the next row").toBe(second);
    await page.keyboard.press("Enter");
    await opened(second, "Enter opens the row j reached");
    await page.keyboard.press("Escape");
    await expectAddress(page, listPath, kept);
    await expectCount(page, rows.length, "Escape");
  });

  // SLOW(>=2s): it seeds the state table's issue, then opens New thread from a record in the split.
  test('the state table: the split (a column of 1,304 px or more), a record open from a list with a search, a filter and a sort that are not the defaults, "New thread" in the bar, then Escape', async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    const listPath = `/issues/${seed.key}/threads`;
    const kept = {
      choice: "all",
      kind: "note",
      order: "oldest",
      q: SEARCH_WORD,
      sort: "started",
    } as const;
    const record = seed.searched[0] ?? "";
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(2560));
    await gotoThreads(page, threadsPath(seed.key, record, kept));
    await expect(openedRecord(page), "the record opens beside the list").toBeVisible();
    await newThreadButton(page).click();
    await expect(
      recordColumn(page).locator("[data-new-thread]"),
      "the form in the record's place"
    ).toBeVisible();
    await expect(openedRecord(page), "no record beside the form").toHaveCount(0);
    await expectAddress(page, listPath, kept);
    await shutChooser(page);
    await page.keyboard.press("Escape");
    await expect(newThreadPanel(page), "Escape leaves New thread").toHaveCount(0);
    await expectAddress(page, listPath, kept);
    await expectCount(page, seed.searched.length, "the list after Escape");
  });

  // SLOW(>=2s): it seeds the state table's issue, then opens and leaves New thread from the list.
  test('the state table: one column, such a list with no record open, "New thread" in the bar, then "Back to the list"; again, then Escape', async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    const listPath = `/issues/${seed.key}/threads`;
    const kept = {
      choice: "all",
      kind: "note",
      order: "oldest",
      q: SEARCH_WORD,
      sort: "started",
    } as const;
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    await gotoThreads(page, threadsPath(seed.key, undefined, kept));
    await expectRows(page, "the searched, filtered, sorted list");
    for (const leave of ["Back to the list", "Escape"] as const) {
      await newThreadButton(page).click();
      await expect(newThreadPanel(page), "the form opens").toBeVisible();
      await expect(threadsList(page), "in the list's place").toBeHidden();
      await expectAddress(page, listPath, kept);
      if (leave === "Escape") {
        await shutChooser(page);
        await page.keyboard.press("Escape");
      } else {
        await stripControl(page, BACK_TO_LIST).click();
      }
      await expect(newThreadPanel(page), `${leave} leaves New thread`).toHaveCount(0);
      await expectAddress(page, listPath, kept);
      await expectCount(page, seed.searched.length, `the list after ${leave}`);
    }
  });

  // SLOW(>=2s): it seeds the state table's issue, then widens the window past the split.
  test("the state table: one column, a record open, the window widens past a 1,304 px column", async ({
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    const record = seed.records.ordered;
    await withIssuePage(context, READER);
    await page.setViewportSize(sizeAt(1440));
    await gotoThreads(page, threadsPath(seed.key, record, { choice: "all" }));
    await expect(openedRecord(page), "the record opens").toBeVisible();
    await expect(threadsList(page), "one column").toBeHidden();
    await page.setViewportSize(sizeAt(2560));
    await expect(threadsList(page), "the list beside the record").toBeVisible();
    await expect(openedRecord(page), "the same record open").toHaveAttribute(
      "data-thread-record",
      record
    );
    const split = await settledValue("the split's widths", () => readWidths(page));
    expect(
      (split.list?.right ?? Number.POSITIVE_INFINITY) <= (split.record?.left ?? 0),
      "the list stands left of the record"
    ).toBe(true);
    await expect(threadRow(page, record), "its row marked").toHaveAttribute("aria-current", "true");
  });

  // SLOW(>=2s): it seeds the state table's issue, then goes back to the list at four widths.
  test('the state table: one column (390 to 1440 px), a record open, "Back to the list"', async ({
    browser,
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    await atEachWidth([390, 1024, 1146, 1440], (width) =>
      onPageAt({ browser, context, page }, width, async (on) => {
        const at = `${width} px`;
        await gotoThreads(on, allList(seed.key));
        await expectRows(on, `All at ${at}`);
        const target = (await drawnRowIds(on))[15];
        if (target === undefined) throw new Error("page 1 holds fewer than 16 rows");
        await threadRow(on, target).scrollIntoViewIfNeeded();
        const before = await settledScrollTop(on);
        await threadRow(on, target).getByRole("link").click();
        await expect(openedRecord(on), `${at}: the record opens`).toBeVisible();
        await stripControl(on, BACK_TO_LIST).click();
        await expect(threadRow(on, target), `${at}: the list again`).toBeVisible();
        expect
          .soft(
            Math.abs((await settledScrollTop(on)) - before),
            `${at}: the list at the scroll it had`
          )
          .toBeLessThanOrEqual(2);
        await expect
          .soft(threadRow(on, target), `${at}: the record's row marked`)
          .toHaveAttribute("aria-current", "true");
      })
    );
  });

  // SLOW(>=2s): it seeds the state table's issue, then sizes the list at 2560 and 3840 px.
  test("the PaneDivider: at 2560 and 3840 px the bar's View and New thread stand inside the list at its default and at its floor, with and without a filter", async ({
    browser,
    context,
    page,
  }) => {
    const seed = await seedStateIssue();
    const record = seed.searched[0] ?? "";
    await atEachWidth([2560, 3840], (width) =>
      onPageAt({ browser, context, page }, width, async (on) => {
        for (const [filter, query] of [
          ["no filter", { choice: "all" }],
          ["a filter", { choice: "all", kind: "note" }],
        ] as const) {
          const at = `${width} px with ${filter}`;
          await gotoThreads(on, threadsPath(seed.key, record, query));
          await expect(openedRecord(on), `${at}: the record opens beside the list`).toBeVisible();
          if (filter === "a filter") {
            await expect
              .soft(filterTrigger(on), `${at}: Filter counts one field`)
              .toHaveAccessibleName(`${FILTER} · 1`);
          }
          const start = await settledValue(`the widths at ${at}`, () => readWidths(on));
          const standard = Math.max(LIST_DEFAULT, start.column / 3);
          expect
            .soft(Math.abs((start.list?.width ?? 0) - standard), `${at}: the list's default`)
            .toBeLessThanOrEqual(2);
          for (const [size, expected] of [
            ["its default", standard],
            ["its floor", LIST_FLOOR],
          ] as const) {
            if (size === "its floor") {
              const divider = await boxOf(threadsDivider(on), `the divider at ${at}`);
              const middle = divider.y + divider.height / 2;
              await on.mouse.move(divider.x + divider.width / 2, middle);
              await on.mouse.down();
              await on.mouse.move(0, middle, { steps: 8 });
              await on.mouse.up();
            }
            const list = await boxOf(threadsList(on), `the list at ${size} at ${at}`);
            expect
              .soft(Math.abs(list.width - expected), `${at}: the list at ${size}`)
              .toBeLessThanOrEqual(2);
            for (const [name, part] of [
              [VIEW, control(threadsBar(on), CONTROL.displayMenu)],
              [NEW_THREAD, newThreadButton(on)],
            ] as const) {
              const shape = await boxOf(part, `${name} at ${size} at ${at}`);
              expect
                .soft(
                  shape.x >= list.x - 0.5 && shape.x + shape.width <= list.x + list.width + 0.5,
                  `${at}: ${name} stands inside the list at ${size}`
                )
                .toBe(true);
            }
          }
          await threadsDivider(on).dblclick();
        }
      })
    );
  });
});

/**
 * The rows of check c-picker (plan v26, "The rows of c-picker"; Verification v12, c-picker; spec
 * v9 R4): New thread's chooser of an agent, `AgentRecipientList`'s single-choice form, read
 * through its roles (`listbox`, `option`, `aria-selected`) as INFRA-7191's c-picker reads it, on
 * the issue `seedPickerAgents` writes. Each row is a `describe` of its title in the plan's words
 * with one case per width of R1, and each case is tagged `@phone`, so that the `iphone` project
 * runs it as well as `chromium`: the plan runs these rows with `--project chromium --project
 * iphone`. Each case opens New thread and first reads the head of its list
 * (`expectIssueAgentsFirst`): with the cause of the production fault put back, options ordered by
 * `last_seen` on every read of the registry, every row fails there at 390 px and names the first
 * row it found.
 */

/** How often the page reads the registry in the row that reads it again: the shell's 15 s, made
 *  short through the suite's seam (`pollAgentListEvery`), so that the page reads the new listing
 *  within a second of Dispatch listing it. */
const PICKER_POLL_MS = 1_000;

/** Opens New thread on the issue of `seed` at `width`, in the project's own page, signed in as the
 *  reader with the new issue page on. */
async function openPickerAt(
  context: BrowserContext,
  page: Page,
  seed: PickerAgents,
  width: number
): Promise<void> {
  await withIssuePage(context, READER);
  await page.setViewportSize(sizeAt(width));
  await gotoThreads(page, allList(seed.key));
  await newThreadButton(page).click();
  await expect(newThreadPanel(page), `${width} px: New thread opens`).toBeVisible();
}

/** The option of `agent` as the chooser draws it before a choice: its name and its state, its
 *  address, and not chosen. */
function pickerOption(agent: PickerAgent, state: "notRunning" | "running"): ChooserOptionReading {
  return { name: chooserOptionName(agent.name, state), selected: false, target: agent.target };
}

/** The options the chooser lists for `seed`, in the order spec R4 asks: the issue's agents first,
 *  its Legion role that no live session holds and then its live session, in the order the server
 *  gives them (the issue's Legion roles, then the agents who wrote in it); then every other agent
 *  the registry lists, which the `@` picker offers, by name: the 120 of the other project. */
function pickerOptions(seed: PickerAgents): ChooserOptionReading[] {
  return [
    pickerOption(seed.vacant, "notRunning"),
    pickerOption(seed.live, "running"),
    ...seed.others.map((agent) => pickerOption(agent, "running")),
  ];
}

/** The first assertion of every row of c-picker, the head of the chooser's list: the issue's
 *  Legion role that no live session holds, then its live session. A list in any other order fails
 *  here and names the first row it found. */
async function expectIssueAgentsFirst(page: Page, seed: PickerAgents, at: string): Promise<void> {
  const options = chooserList(page).getByRole("option");
  await expect(
    options.first(),
    `${at}: the first row is the issue's Legion role that no live session holds`
  ).toHaveAccessibleName(chooserOptionName(seed.vacant.name, "notRunning"));
  await expect(
    options.nth(1),
    `${at}: the second row is the issue's live session`
  ).toHaveAccessibleName(chooserOptionName(seed.live.name, "running"));
}

/** Fails unless the chooser's open list marks `chosen` alone: its option `aria-selected="true"`
 *  and drawn with its mark, and no other option chosen or marked (`NEW-11`). */
async function expectChosenMark(page: Page, chosen: PickerAgent, at: string): Promise<void> {
  const selected = chooserList(page).getByRole("option", { selected: true });
  await expect(selected, `${at}: one option is chosen`).toHaveCount(1);
  await expect(selected, `${at}: the chosen option is ${chosen.name}'s`).toHaveId(
    chooserOptionId(chosen.target)
  );
  await expect(selected, `${at}: the chosen option carries its mark`).toContainText(CHOSEN_MARK);
  await expect(
    chooserList(page).getByRole("option").filter({ hasText: CHOSEN_MARK }),
    `${at}: no other option carries the mark`
  ).toHaveCount(1);
}

// `@phone` on every case: plan v26 runs the rows of c-picker on chromium and iphone at each width.
// SLOW(>=2s): each case seeds an issue, a Legion role and 121 live sessions, opens New thread and
// waits for the page to read the registry again.
test.describe("c-picker: New thread lists the issue's agents first, and no row moves when the registry is read again", () => {
  for (const width of R1_WIDTHS) {
    test(`${width} px @phone`, async ({ context, page }) => {
      const at = `${width} px`;
      const seed = await seedPickerAgents();
      await pollAgentListEvery(context, PICKER_POLL_MS);
      await openPickerAt(context, page, seed, width);
      await expectIssueAgentsFirst(page, seed, at);
      const listed = pickerOptions(seed);
      const options = chooserList(page).getByRole("option");
      await expect(options, `${at}: one option for each agent`).toHaveCount(listed.length);
      expect(
        await chooserOptions(page),
        `${at}: the issue's agents, then every other agent by name, each one option once`
      ).toEqual(listed);
      for (const role of ["heading", "group"] as const) {
        await expect(
          chooserList(page).getByRole(role),
          `${at}: no ${role} in the list, as the reviewed layouts draw none`
        ).toHaveCount(0);
      }
      for (const agent of [seed.vacant, seed.others[0]]) {
        if (agent === undefined) throw new Error("The picker seed has no other agent.");
        const key = agent.name.match(/[A-Z][A-Z0-9]*-\d+$/u)?.[0];
        if (key === undefined) throw new Error("The picker seed's agent has no issue key.");
        const keyRun = chooserOption(page, agent.name).locator("[data-name-key]");
        await expect(keyRun, `${at}: ${agent.name}'s protected key`).toContainText(key);
        expect(await referenceRunLines(keyRun, key), `${at}: the key itself never breaks`).toBe(1);
      }

      // The keys highlight the fourth row, the second agent of the other project.
      for (let press = 0; press < 3; press += 1) await page.keyboard.press("ArrowDown");
      const highlighted = chooserOptionId(listed[3]?.target ?? "");
      await expect(chooserSearch(page), `${at}: the keys highlight the fourth row`).toHaveAttribute(
        "aria-activedescendant",
        highlighted
      );

      // The registry read again: a new `last_seen` for every session, which a list ordered by it
      // would follow, and a newcomer, whose option shows that the page drew that read.
      await relistPickerAgents(seed);
      await expect(
        options,
        `${at}: the page draws the read again, its newcomer after every row`
      ).toHaveCount(listed.length + 1);
      expect(await chooserOptions(page), `${at}: no row moves`).toEqual([
        ...listed,
        pickerOption(seed.newcomer, "running"),
      ]);
      await expect(
        chooserSearch(page),
        `${at}: the highlighted row stays highlighted`
      ).toHaveAttribute("aria-activedescendant", highlighted);
      await installFaults(page, [{ answer: "fail", path: /^\/api\/v1\/agents$/ }]);
      await expectChooserFailure(page, `${at}: refresh failure with retained rows`);
      await expect(options, `${at}: a failed refresh retains every available choice`).toHaveCount(
        listed.length + 1
      );
    });
  }
});

// `@phone` on every case: plan v26 runs the rows of c-picker on chromium and iphone at each width.
// SLOW(>=2s): each case seeds an issue, a Legion role and 121 live sessions, then chooses twice
// in New thread.
test.describe("c-picker: a press chooses each of the issue's agents, and the chosen row carries its mark", () => {
  for (const width of R1_WIDTHS) {
    test(`${width} px @phone`, async ({ context, page }) => {
      const at = `${width} px`;
      const seed = await seedPickerAgents();
      await openPickerAt(context, page, seed, width);
      await expectIssueAgentsFirst(page, seed, at);
      await expect(
        chooserList(page).getByRole("option", { selected: true }),
        `${at}: no option is chosen as New thread opens`
      ).toHaveCount(0);
      // The box uses the chosen agent's display name, whether its role is held or vacant.
      for (const [chosen, boxName] of [
        [seed.live, seed.live.name],
        [seed.vacant, seed.vacant.name],
      ] as const) {
        await chooserOption(page, chosen.name).click();
        await expect(
          chooserList(page),
          `${at}: a press on ${chosen.name} shuts the list`
        ).toHaveCount(0);
        await expect(
          chooserTrigger(page),
          `${at}: the trigger names ${chosen.name}`
        ).toHaveAccessibleName(`${CHOOSER} ${chosen.name}`);
        const key = chosen.name.match(/[A-Z][A-Z0-9]*-\d+$/u)?.[0];
        if (key !== undefined) {
          expect(
            await referenceRunLines(chooserTrigger(page).locator("[data-name-key]"), key),
            `${at}: the chosen key stays whole`
          ).toBe(1);
        }
        await expect(
          newThreadPanel(page).getByText(toAgent(boxName)),
          `${at}: the box names ${chosen.name}`
        ).toBeVisible();
        await chooserTrigger(page).click();
        await expectChosenMark(page, chosen, at);
      }
    });
  }
});

// `@phone` on every case: plan v26 runs the rows of c-picker on chromium and iphone at each width.
// SLOW(>=2s): each case seeds an issue, a Legion role and 121 live sessions, then chooses from
// New thread's filter with the keys.
test.describe("c-picker: from the filter, ArrowDown and Enter choose, and one Tab reaches the message box", () => {
  for (const width of R1_WIDTHS) {
    test(`${width} px @phone`, async ({ context, page }) => {
      const at = `${width} px`;
      const seed = await seedPickerAgents();
      await openPickerAt(context, page, seed, width);
      await expectIssueAgentsFirst(page, seed, at);
      const filter = chooserSearch(page);
      const box = newThreadPanel(page).getByRole("textbox", { exact: true, name: MESSAGE });
      await expect(filter, `${at}: the caret stands in the filter`).toBeFocused();
      await expect(filter, `${at}: the filter is the shared SearchBox`).toHaveAttribute(
        "data-control",
        CONTROL.searchBox
      );
      await expect(filter, `${at}: the first row is highlighted`).toHaveAttribute(
        "aria-activedescendant",
        chooserOptionId(seed.vacant.target)
      );
      await page.keyboard.press("ArrowDown");
      await expect(filter, `${at}: ArrowDown walks to the live session`).toHaveAttribute(
        "aria-activedescendant",
        chooserOptionId(seed.live.target)
      );
      await page.keyboard.press("Enter");
      await expect(chooserList(page), `${at}: Enter chooses and shuts the list`).toHaveCount(0);
      await expect(
        chooserTrigger(page),
        `${at}: the trigger names the live session`
      ).toHaveAccessibleName(`${CHOOSER} ${seed.live.name}`);

      // The list opened again holds that choice, and one Tab from its filter reaches the box.
      await chooserTrigger(page).click();
      await expect(filter, `${at}: the caret stands in the filter again`).toBeFocused();
      await expectChosenMark(page, seed.live, at);
      await page.keyboard.press("Tab");
      await expect(box, `${at}: one Tab from the filter reaches the message box`).toBeFocused();
      await expect(chooserList(page), `${at}: Tab shuts the list`).toHaveCount(0);
    });
  }
});

// `@phone` on every case: plan v26 runs the rows of c-picker on chromium and iphone at each width.
// SLOW(>=2s): each case seeds an issue, a Legion role and 121 live sessions, then sends from New
// thread and reads the message back.
test.describe("c-picker: Send delivers the message to the chosen agent", () => {
  for (const width of R1_WIDTHS) {
    test(`${width} px @phone`, async ({ context, page }) => {
      const at = `${width} px`;
      const seed = await seedPickerAgents();
      await openPickerAt(context, page, seed, width);
      await expectIssueAgentsFirst(page, seed, at);
      await chooserOption(page, seed.live.name).click();
      await expect(
        chooserTrigger(page),
        `${at}: the trigger names the live session`
      ).toHaveAccessibleName(`${CHOOSER} ${seed.live.name}`);
      const words = `Start the copies after the checks (${at}).`;
      await writeMessage(page, words);
      await newThreadPanel(page).getByRole("button", { exact: true, name: SEND }).click();
      await expect(page, `${at}: Send opens the new thread`).toHaveURL(
        new RegExp(`/issues/${seed.key}/threads/[0-9a-f-]{36}`)
      );
      const id = new URL(page.url()).pathname.split("/").at(-1) ?? "";
      const read = (await readMessage(id)).message;
      expect(read.id, `${at}: the message read back is the thread's root`).toBe(id);
      expect(read.in_reply_to, `${at}: it answers no other message`).toBeNull();
      expect(read.issue_key, `${at}: it is the issue's`).toBe(seed.key);
      expect(read.target, `${at}: its target is the chosen agent`).toBe(seed.live.target);
      expect(read.body, `${at}: it holds the words`).toBe(words);
    });
  }
});

// `@phone` on every case: plan v26 runs the rows of c-picker on chromium and iphone at each width.
// SLOW(>=2s): each case seeds an issue, a Legion role and 121 live sessions, then reads New thread
// and the Inbox's compose dialog.
test.describe("c-picker: New thread's chooser is AgentRecipientList, and the compose dialog draws the form it draws on main", () => {
  for (const width of R1_WIDTHS) {
    test(`${width} px @phone`, async ({ context, page }) => {
      const at = `${width} px`;
      const seed = await seedPickerAgents();
      await openPickerAt(context, page, seed, width);
      await expectIssueAgentsFirst(page, seed, at);
      await expect(
        chooserForm(page),
        `${at}: New thread's chooser carries AgentRecipientList's mark of its single-choice form`
      ).toHaveCount(1);
      await expect(
        listTrigger(chooserForm(page), CHOOSER),
        `${at}: that form holds the chooser's trigger`
      ).toHaveCount(1);
      await expect(chooserSearch(page), `${at}: its filter is SearchBox's`).toHaveAttribute(
        "data-control",
        CONTROL.searchBox
      );
      await expect(chooserList(page), `${at}: it chooses one agent`).not.toHaveAttribute(
        "aria-multiselectable",
        "true"
      );

      // The Inbox's compose dialog: its recipient popover over a list of the live sessions, where
      // the reader chooses one or more, with no single-choice form and no group of the issue's
      // agents, as `main` draws it.
      await page.goto("/");
      await newMessageButton(page).click();
      const dialog = composeDialog(page);
      await expect(dialog, `${at}: New message opens the compose dialog`).toBeVisible();
      await expect(
        dialog.locator("[data-agent-choice]"),
        `${at}: the compose dialog draws no single-choice form`
      ).toHaveCount(0);
      await listTrigger(dialog, RECIPIENTS).click();
      const recipients = recipientsList(page);
      await expect(
        recipients,
        `${at}: the recipient list is a popover where the reader chooses one or more`
      ).toHaveAttribute("aria-multiselectable", "true");
      await expect(recipientsSearch(page), `${at}: the list's own search`).toBeVisible();
      await expect(
        recipientsSearch(page),
        `${at}: its search is MultiSelect's own box, not SearchBox`
      ).not.toHaveAttribute("data-control", CONTROL.searchBox);
      const sessions = [seed.live, ...seed.others];
      await expect(
        recipients.getByRole("option"),
        `${at}: one option for each live session`
      ).toHaveCount(sessions.length);
      for (const session of sessions) {
        await expect(
          recipients.getByRole("option", { exact: true, name: session.name }),
          `${at}: the session ${session.name} is one option`
        ).toHaveCount(1);
      }
      await expect(
        recipients.getByRole("option", { name: seed.vacant.name }),
        `${at}: no group of the issue's agents: its role that no live session holds is not listed`
      ).toHaveCount(0);
      for (const session of [seed.live, ...seed.others.slice(0, 1)]) {
        await recipients.getByRole("option", { exact: true, name: session.name }).click();
      }
      await expect(
        recipients.getByRole("option", { selected: true }),
        `${at}: two presses choose two sessions`
      ).toHaveCount(2);
      await expect(recipients, `${at}: the list stays open for more`).toBeVisible();
    });
  }
});

// SLOW(>=2s): it seeds three conversations with more than 200 replies, each beside an unrelated
// conversation, and opens each old address through the real page's redirect, then reads one
// earlier page explicitly.
test("focused-old-address: old replies and quoted records keep bounded focus and column placement", async ({
  browser,
}) => {
  test.setTimeout(LARGEST_ROW_MS);
  for (const kind of ["thread", "quote", "note"] as const) {
    await test.step(kind, async () => {
      const seed = await seedOldMessageAddress(kind);
      const fresh = await freshPage(browser, 2560);
      const on = fresh.page;
      await on
        .context()
        .addInitScript(
          (key) => window.localStorage.setItem(key, "newest"),
          userPreferenceStorageKey(READER, "inbox.thread-order")
        );
      const bounded: URL[] = [];
      const unpaged: URL[] = [];
      const conversations: URL[] = [];
      on.on("request", (request) => {
        if (request.method() !== "GET") return;
        const url = new URL(request.url());
        if (/^\/api\/v1\/messages\/[^/]+$/.test(url.pathname)) {
          (url.searchParams.has("replies_limit") ? bounded : unpaged).push(url);
        }
        if (
          url.pathname === `/api/v1/issues/${seed.key}/messages` &&
          !url.searchParams.has("order")
        ) {
          conversations.push(url);
        }
      });
      const gate = await gateRequests(
        on,
        "GET",
        /^\/api\/v1\/messages\/[^/]+$/,
        (url) => !url.searchParams.has("replies_before")
      );
      try {
        await on.goto(`/issues/${seed.key}/messages/${seed.target}`);
        await expect(on, `${kind}: the exact R8 record`).toHaveURL(
          new RegExp(`/issues/${seed.key}/threads/${seed.record}$`)
        );
        await expect
          .poll(gate.held, { message: `${kind}: the first bounded read is held` })
          .toBe(1);
        await expect(recordColumn(on), `${kind}: the split's own column`).toHaveAttribute(
          "id",
          "threads-record"
        );
        await expect(recordEntry(on, seed.target), `${kind}: the page has not arrived`).toHaveCount(
          0
        );
        const outer = await settledScrollTop(on);
        gate.release();
        const entry = recordEntry(on, seed.target);
        await expect(entry, `${kind}: one old target`).toHaveCount(1);
        await expect(entry, `${kind}: real keyboard focus`).toBeFocused();
        await expect(entry, `${kind}: visible after its late page`).toBeInViewport({ ratio: 0.75 });
        await expect(
          choicePart(on, kind === "note" ? "all" : "agents"),
          `${kind}: its conversation's choice`
        ).toHaveAttribute("aria-pressed", "true");
        expect(
          (await readEntries(on)).map(({ id }) => id).sort(),
          `${kind}: exactly the actual root, the target and the newest page, each once`
        ).toEqual([seed.record, seed.target, ...seed.page].sort());
        await expect(
          recordEntries(on),
          `${kind}: only the page, target and actual root`
        ).toHaveCount(202);
        await expect(openedRecord(on), `${kind}: its own reply count`).toContainText(
          `${seed.replies} replies`
        );
        const column = recordColumn(on);
        expect(
          await settledScrollTop(column),
          `${kind}: only the record column reveals the target`
        ).toBeGreaterThan(0);
        const inside = await boxOf(entry, `${kind}: the target after placement`);
        const port = await boxOf(column, `${kind}: the record scrollport`);
        expect(inside.y, `${kind}: the target starts inside the column`).toBeGreaterThanOrEqual(
          port.y
        );
        expect(
          inside.y + inside.height,
          `${kind}: the target ends inside the column`
        ).toBeLessThanOrEqual(port.y + port.height + 1);
        expect(
          Math.abs((await settledScrollTop(on)) - outer),
          `${kind}: the surrounding page stays where it was`
        ).toBeLessThanOrEqual(1);
        if (kind === "quote") {
          await expect(recordQuote(on), "the actual quote-root keeps its quote").toBeVisible();
          await expect(
            recordEntry(on, seed.thread),
            "no fabricated thread-root in the quote"
          ).toHaveCount(0);
          await expect(
            recordEntry(on, seed.foreign ?? ""),
            "no foreign reply in the quote"
          ).toHaveCount(0);
        }
        expect(unpaged, `${kind}: no added whole-thread read`).toHaveLength(0);
        expect(
          conversations,
          `${kind}: only the outline's existing conversation read`
        ).toHaveLength(1);
        expect(
          bounded,
          `${kind}: no automatic earlier-page walk or second first page`
        ).toHaveLength(1);
        expect(bounded[0]?.searchParams.get("replies_limit")).toBe("200");
        expect(bounded[0]?.searchParams.has("replies_before")).toBe(false);

        await openedRecord(on)
          .getByRole("button", {
            exact: true,
            name: earlierReplies(seed.earlier, 0),
          })
          .click();
        await expect(
          recordEntries(on),
          `${kind}: manual pages deduplicate the supplement`
        ).toHaveCount(seed.replies + 1);
        await expect(entry, `${kind}: the addressed reply still occurs once`).toHaveCount(1);
        await expect(
          openedRecord(on),
          `${kind}: no count drift after an earlier page`
        ).toContainText(`${seed.replies} replies`);
        expect(bounded, `${kind}: only the requested earlier page was added`).toHaveLength(2);
        expect(bounded[1]?.searchParams.get("replies_limit")).toBe("200");
        expect(bounded[1]?.searchParams.has("replies_before")).toBe(true);
        await openedRecord(on).getByRole("button", { exact: true, name: SHOW_FEWER }).click();
        await expect(entry, `${kind}: the reader can fold the addressed entry`).toHaveCount(0);
        const field = footBox(on).getByRole("textbox", { exact: true, name: REPLY });
        await field.fill(DRAFT);
        await on.setViewportSize(sizeAt(2600));
        await column.evaluate((node) => {
          node.scrollTop += 40;
        });
        await nextFrames(on);
        await expect(field, `${kind}: incidental renders do not steal the caret`).toBeFocused();
        await expect(field, `${kind}: the pending draft stays`).toHaveValue(DRAFT);
        await expect(entry, `${kind}: incidental renders do not reopen the fold`).toHaveCount(0);
        expect(
          bounded,
          `${kind}: folding, typing, scrolling and resizing add no page reads`
        ).toHaveLength(2);
        expect(unpaged, `${kind}: no whole-thread fallback`).toHaveLength(0);
        expect(conversations, `${kind}: no added conversation read`).toHaveLength(1);
      } finally {
        gate.release();
        await fresh.close();
      }
    });
  }
});
