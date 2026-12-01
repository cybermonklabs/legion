/** the rows time the new issue page's loads in Chromium, its processor slowed, on an issue the
 *  server seeds at the largest issue's shape: how soon each view's first screen is painted, how
 *  soon each act shows its result during the load and after it, and whether a box the page drew
 *  moves, which the server's own answers to the issue, tree and view reads, their timing, the
 *  live socket's events and the edit notices of the seed's documents decide */

import { setTimeout as sleep } from "node:timers/promises";
import type { BrowserContext, Page, Request } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import type { Preset } from "../web/src/features/issue-page/page-words";
import { listIssueAsks } from "./api";
import {
  BLOCK_EDITOR_READY_MARK,
  BLOCK_EDITOR_START_MARK,
  BLOCK_EDITOR_TASK_MS,
  blockEditorMeasures,
  forbiddenReadsIn,
  isRoomSocket,
  longestTaskInWindow,
  readMark,
  waitForMark,
} from "./block-editor";
import {
  ACT_MS,
  AFTER_LOAD_INDENT,
  AFTER_LOAD_TITLE,
  actAddress,
  actRowTitle,
  afterLoadOrder,
  answeredQuestion,
  boundWord,
  FIRST_SCREEN_MS,
  FOLD_AT_THE_END,
  fastChangesGate,
  fiveLoads,
  holdAct,
  holdBound,
  holdTasks,
  INDENT_TITLE,
  LAYOUT_SHIFT,
  LOAD_ACTS,
  LOAD_ROW_SELECTOR,
  LOAD_VIEWS,
  LOADS,
  loadCpuRate,
  loadWidth,
  makeSteps,
  namedRow,
  type OpenedLoad,
  oneLoad,
  outlineRowSelector,
  outlineRows,
  printReading,
  printUnshown,
  test,
  untilReadings,
} from "./issue-page-load";
import { WAITING_QUESTION } from "./issue-page-t-scale";
import { owedUnless } from "./issue-page-t-tree";
import { typefaceAddress } from "./issue-page-typeface";
import {
  ANSWER_GROUP,
  actReading,
  BOX_GROUPS,
  boxesMoved,
  drawnBelow,
  FIRST_SCREEN_PUBLICATION,
  FIRST_SCREEN_PUBLICATION_MS,
  firstScreenOf,
  firstScreenPaint,
  groupsUndrawn,
  inShortUndrawn,
  type LoadCapture,
  type LoadRecord,
  largestContentfulPaint,
  layoutShift,
  longestTaskAfterViewRow,
  measuresOf,
  moveLine,
  NAMED_GROUP,
  namedRowAt,
  pageShape,
  publicationTask,
  type ResourceEntry,
  readingLine,
  recordOf,
  rowPlaceSince,
  rowsMovedSince,
  underHeader,
  waitForLoadEnd,
} from "./load-instruments";
import { refuseASharedRun } from "./main-thread-hold";
import { expect } from "./test";

/**
 * Prints, for each load whose layout shift is over half of its limit, the shifts of the window
 * that read it, each with the elements it moved, and when the page's typefaces finished loading
 * (`fontsDone`), so a row that fails on a shift names what moved in the run that failed it.
 */
function printShifts(
  bound: string,
  loads: readonly { readonly record: Pick<LoadRecord, "cls" | "fontsDone"> }[]
): void {
  for (const [at, load] of loads.entries()) {
    const window = load.record.cls.at(-1);
    if (window === undefined || window.value <= LAYOUT_SHIFT / 2) continue;
    const fonts = load.record.fontsDone.map((time) => time.toFixed(0)).join(",");
    printReading(
      `${bound}.window load=${at + 1} value=${window.value.toFixed(3)} fonts-done=${fonts || "none"}`
    );
    for (const shift of window.shifts) {
      printReading(
        `${bound}.shift load=${at + 1} at=${shift.startTime.toFixed(0)} ` +
          `value=${shift.value.toFixed(4)} recent=${shift.hadRecentInput} ${shift.sources.join(" | ")}`
      );
    }
  }
}

/** What the page marks as a press begins to hold the header's count, and as it lets that go
 *  (`HOLD_BEGUN_MARK` and `HOLD_LET_GO_MARK` of `web/src/features/issue-page/view-press.tsx`, which
 *  this file does not import: its module draws, and the rows' side runs no React). */
const HOLD_BEGUN_MARK = "view-press-hold";
const HOLD_LET_GO_MARK = "view-press-hold-let-go";

/** The boxes Row 5 reads while a press holds the header's count: the header's controls and its
 *  band, as Row 1's recorder reads them (`BOX_GROUPS`), and the stage's rows in the viewport. */
const HOLD_BOX_GROUPS = {
  "header's band": BOX_GROUPS["header's band"],
  "header's controls": BOX_GROUPS["header's controls"],
  "stage's rows": [LOAD_ROW_SELECTOR],
} as const satisfies Readonly<Record<string, readonly string[]>>;

/** One box the hold's recorder kept, rounded to whole pixels, at the recorder's frame (`frame`,
 *  the result's frame being 0) where the element was first drawn in the window or its box
 *  changed: its size and its place in the viewport (`at`) and in the document (`in`), the page's
 *  scroll added, so a scroll of the page is told from a move of the box. */
interface HoldBox {
  readonly at: string;
  readonly frame: number;
  readonly group: string;
  readonly id: number;
  readonly in: string;
  readonly label: string;
  readonly size: string;
  /** The page's time at the frame's callback. */
  readonly time: number;
}

/** The hold's recorder in the page (`watchHoldBoxes`). */
interface HoldRecorder {
  readonly boxes: HoldBox[];
  done: boolean;
  readonly started: number;
  stopped: boolean;
}

/**
 * Starts Row 5's recorder of the header's and the stage's boxes for a press, the step armed under
 * `index`, as Row 1's frame recorder keeps them (`load-instruments.ts`' `recordBoxes`): for each
 * frame, each element of `HOLD_BOX_GROUPS` whose box differs from the last it had, a row of the
 * stage only once it has stood in the viewport. Started just before the press, it reads nothing
 * until the frame that shows the press's result (`__loadInstruments.shown`, whose frame callback
 * runs before this one's in each frame), so the reader's own act - the view the press left taken
 * off, the view pressed drawn, a menu closed - is no part of it. It reads each frame's boxes in a
 * task the frame's callback posts, which runs once the frame is painted: so it reads the layout
 * that frame painted and puts no work before its paint, and the act's reading, which runs to the
 * paint of the rows the result drew or to the callback of the result's frame (`actReading`), pays
 * nothing for it. From the result's frame it runs until the press's hold is let go
 * (`HOLD_LET_GO_MARK`), through the frame that paints what it let go and one frame more, and then
 * stops itself (`done`);
 * `holdMoves` stops it where the press held nothing.
 */
async function watchHoldBoxes(page: Page, index: number): Promise<void> {
  await page.evaluate(
    ({ act, groups, letGo, stage }) => {
      const ids = new WeakMap<Element, number>();
      let lastId = 0;
      const lastBoxes = new WeakMap<Element, string>();
      const seen = new WeakSet<Element>();
      const recorder: HoldRecorder = {
        boxes: [],
        done: false,
        started: performance.now(),
        stopped: false,
      };
      Reflect.set(window, "__holdBoxes", recorder);
      let frame = -1;
      let after = 0;
      const read = () => {
        if (recorder.stopped) return;
        const time = performance.now();
        for (const [group, selectors] of Object.entries(groups)) {
          for (const element of document.querySelectorAll(selectors.join(", "))) {
            const rect = element.getBoundingClientRect();
            if (rect.width === 0 && rect.height === 0) continue;
            if (group === stage && !seen.has(element)) {
              if (rect.bottom <= 0 || rect.top >= window.innerHeight) continue;
              seen.add(element);
            }
            const size = `${Math.round(rect.width)}x${Math.round(rect.height)}`;
            const at = `(${Math.round(rect.x)}, ${Math.round(rect.y)})`;
            const place = `(${Math.round(rect.x + window.scrollX)}, ${Math.round(rect.y + window.scrollY)})`;
            const kept = `${size} ${at} ${place}`;
            if (lastBoxes.get(element) === kept) continue;
            lastBoxes.set(element, kept);
            let id = ids.get(element);
            if (id === undefined) {
              lastId += 1;
              id = lastId;
              ids.set(element, id);
            }
            // The script reads the DOM in the page itself: the element's words are its own, as
            // the page drew it in this frame, and no Playwright probe of a state still to come.
            const words = (element.textContent ?? "").replace(/\s+/g, " ").trim();
            const label =
              element.getAttribute("aria-label") ??
              (words.slice(0, 48) || element.tagName.toLowerCase());
            recorder.boxes.push({ at, frame, group, id, in: place, label, size, time });
          }
        }
        const letGoAt = performance
          .getEntriesByName(letGo, "mark")
          .find((mark) => mark.startTime > recorder.started)?.startTime;
        if (letGoAt !== undefined && time > letGoAt) after += 1;
        if (after >= 2) {
          recorder.done = true;
          recorder.stopped = true;
        }
      };
      const painted = new MessageChannel();
      painted.port1.onmessage = read;
      const tick = () => {
        if (recorder.stopped) return;
        requestAnimationFrame(tick);
        if (frame < 0 && window.__loadInstruments?.shown(act) !== true) return;
        frame += 1;
        painted.port2.postMessage(null);
      };
      requestAnimationFrame(tick);
    },
    { act: index, groups: HOLD_BOX_GROUPS, letGo: HOLD_LET_GO_MARK, stage: "stage's rows" }
  );
}

/**
 * What the recorder Row 5 started before a press (`watchHoldBoxes`) read, once the press's result
 * shows: where the press held the header's count (`HOLD_BEGUN_MARK`), each box of the header or
 * the stage that moved after the frame that showed the result, up to the frame that paints what
 * the hold let go and one frame after it, in words; none where the press held nothing, and the
 * recorder stopped. A box moved where its size changed, or where its place changed both in the
 * viewport and in the document: a box the page's scroll carries keeps its place in the document,
 * and one stuck to the viewport's top keeps its place there, so a scroll moves neither.
 */
async function holdMoves(
  page: Page
): Promise<{ readonly boxes: number; readonly held: boolean; readonly moves: readonly string[] }> {
  // The press's handler set the mark in the press's own task, before the result this act waited
  // for, so the one read below sees every mark that press can set.
  const held = await page.evaluate(
    ({ begun }) => {
      const recorder = Reflect.get(window, "__holdBoxes") as HoldRecorder | undefined;
      return (
        recorder !== undefined &&
        performance
          .getEntriesByName(begun, "mark")
          .some((mark) => mark.startTime >= recorder.started)
      );
    },
    { begun: HOLD_BEGUN_MARK }
  );
  if (held) {
    await page.waitForFunction(
      () => (Reflect.get(window, "__holdBoxes") as HoldRecorder | undefined)?.done === true,
      null,
      { timeout: 30_000 }
    );
  }
  // The recorder stopped itself after the frame that painted what the hold let go (`done`), or
  // the press held nothing to wait for, so this one read holds every box of the window.
  const boxes = await page.evaluate(() => {
    const recorder = Reflect.get(window, "__holdBoxes") as HoldRecorder | undefined;
    if (recorder === undefined) return [];
    recorder.stopped = true;
    // A later press that starts no recorder of its own reads none of this one's boxes.
    Reflect.deleteProperty(window, "__holdBoxes");
    return recorder.boxes;
  });
  if (!held) return { boxes: boxes.length, held, moves: [] };
  const first = boxes[0]?.time ?? 0;
  const last = new Map<number, HoldBox>();
  const moves: string[] = [];
  for (const kept of boxes) {
    const before = last.get(kept.id);
    last.set(kept.id, kept);
    if (before === undefined) continue;
    if (before.size === kept.size && (before.at === kept.at || before.in === kept.in)) continue;
    moves.push(
      `${kept.group} "${kept.label}" changed its box ${Math.round(kept.time - first)} ms after ` +
        `the result's frame (frame ${kept.frame}), from ${before.size} at ${before.at} ` +
        `(${before.in} in the document) to ${kept.size} at ${kept.at} (${kept.in} in the document)`
    );
  }
  return { boxes: boxes.length, held, moves };
}

/**
 * The load rows of `c-load-1440` and `c-load-390`, in the projects `chromium-load` (1440 by 900,
 * the processor slowed by 2) and `iphone-load` (390 px, slowed by 4), one worker and no retry.
 * Each bound is read over five loads of the seed (`seedLargestShape`), each in a new browser
 * context so its cache is empty, and holds when the fourth smallest of its five readings meets
 * it; each row prints one reading line for each bound it reads (`holdBound`). A row reads the
 * clock, so it refuses a run of more than one worker before it reads one (`refuseASharedRun`).
 *
 * - Row 1 (R1, R2, R3): a load of each view's own address with no input paints its first screen,
 *   the rows in the viewport under the header as the load ends, within 2.5 s by Element Timing,
 *   and its largest contentful paint by then; no task after the first drawing of the view row
 *   runs over 200 ms; the layout shift is at most 0.1; and no control of the view row or the
 *   header, nor the header's band, nor a row in the viewport changes its box after its first
 *   drawing, but in a frame of the typeface's swap. Dashboard, Threads and Documents are owed
 *   until their parts add them to the view row's list.
 * - Row 2 (R3): three named loads, each named in a line before its bounds. In each, every part
 *   the load names stands in the viewport under the header at the first drawing of the rows and
 *   keeps its place and its size until the load has ended. The first names the last row
 *   Conversation draws as the load ends - a child issue's row on the seed, named at `?node=` of
 *   its key - or, where no address names that row, the last row before it that one does
 *   (`named-row.last-row` or `named-row.last-addressed-row`). The second names an answered
 *   question of the seed's spec by its own address, and records the question's row and its
 *   answer, which the page draws as the person's decision (root R4; no separate decision is made
 *   from an answer, decision 534) (`named-row.answered-question`); where the seed holds no
 *   answered question in its spec, the row fails and says so. The third names the ask the root's
 *   first focus names (`named-row.first-focus`).
 * - Row 3 (R3): with the typeface's file answered 3 s late, the layout shift is at most 0.1.
 * - Row 4 (R2): each act of the width, made at the first moment it can be made, shows its result
 *   within 200 ms, as `holdAct` reads an act that needs a read; no Event Timing entry and no task
 *   after the first drawing of the view row runs over 200 ms. At 390 px the first screen is the
 *   children's section and holds no row of the outline with children, so the row a fold and an
 *   unfold act on - the first in the document that holds children - is scrolled into view first,
 *   and the act is made at the first moment after that; at 1440 px it is the first such row in
 *   the viewport, as the first drawing of the rows draws it. `Enter`, like `k`, first steps
 *   forward with `j`, and its result is the caret in the focused row's text.
 * - Row 5 (R2): each act, made once in each load after it has ended, shows its result within
 *   200 ms, read as Row 4 reads it, with `Enter` made four times (`AFTER_LOAD_ENTERS`): in
 *   Conversation and in Graph, on a row already drawn and on one that the view's root paging
 *   control draws. Each row is pressed on its words first and left with Escape after. A control
 *   an earlier act scrolled out of reach is scrolled back into view first (`revealStep`).
 * - Row 5's Indent (R2), a row of its own beside Row 5, since `owedUnless` skips the whole row it
 *   is called in: in each of five loads of Graph, once the load has ended, `Enter` on the first
 *   row whose node Graph indents and which has a sibling above it, then `Tab`, which draws the
 *   node as a child of that sibling within 200 ms (`AFTER_LOAD_INDENT`), read once, since the
 *   page draws it before the server answers; `Shift+Tab` puts it back after the reading, and the
 *   row waits for that write's answer. It is owed while the fast-changes part is not under this
 *   branch's head (`fastChangesGate`).
 * - Row 7 (R3): in each of five loads of Conversation, during the load, while rows below are
 *   still to come, the window is scrolled to the end of the drawn outline and the last drawn row
 *   in the viewport whose children are drawn under it is folded (`FOLD_AT_THE_END`). From the
 *   fold's first frame to the end of the load, no row in the viewport changes its place, but in a
 *   frame of the typeface's swap, and the folded row keeps its place in the viewport, while the
 *   next slices draw rows below it (`drawnBelow`). A load in which none was drawn there made the
 *   fold after the rows below were drawn and tested nothing: it is no reading, and the row makes
 *   one more load in its place, up to five more in all, and fails unless five loads give a
 *   reading (`untilReadings`).
 *
 * The rows of one worker share its seed (`test` of `e2e/issue-page-load.ts`), so they run in the
 * order they are written, and Row 2, whose first focus seeds an ask that waits on the reader in
 * a phase of its own, comes last: a row after it would seed the shape again first.
 */

// The rows share the worker's seed, and are read in the order written: `default` runs them in
// one worker in that order, where `serial` would skip every row after one that failed and print
// none of its readings.
test.describe.configure({ mode: "default" });

/** How long a row of five loads may take. */
const LOAD_ROW_MS = 300_000;

/** How long the row of every act after the load may take: five loads, each with every act of
 *  its width and four `Enter`s made once and waited out. */
const AFTER_LOAD_ROW_MS = 1_200_000;

/** How long the row of the named rows may take: sixteen loads and the seed of its first focus. */
const NAMED_ROW_MS = 1_200_000;

/** How long the row of the held typeface holds the typeface's file back. */
const TYPEFACE_HOLD_MS = 3_000;

/** A load once it has ended: when it did, and what the init script collected. */
async function ended({
  page,
  requests,
}: OpenedLoad): Promise<{ readonly end: number; readonly record: LoadRecord }> {
  const end = await waitForLoadEnd(page, requests);
  return { end, record: await recordOf(page) };
}

/** Holds the typeface's file back on a load's context: `address` is answered 3 s late. */
function holdTypeface(address: string): (context: BrowserContext) => Promise<void> {
  return async (context) => {
    // A predicate, not the address as a pattern: Playwright reads a string as a glob.
    await context.route(
      (url) => url.href === address,
      async (route) => {
        // The hold is what the row reads: the page's text stands in the fallback face for these
        // 3 s, and the swap that ends them is the shift the row bounds.
        await sleep(TYPEFACE_HOLD_MS);
        await route.continue();
      }
    );
  };
}

for (const view of LOAD_VIEWS) {
  // SLOW(>=2s): five cold loads of the seeded issue at the slowed rate, each waited out to its end.
  test(`a load of ${view.name} draws its first screen within 2.5 s`, async ({
    browser,
    loadSeeds,
  }, testInfo) => {
    refuseASharedRun();
    owedUnless(view.gate);
    test.setTimeout(LOAD_ROW_MS);
    const rate = loadCpuRate(testInfo.project.name);
    const seeded = await loadSeeds.shape();
    const loads = await fiveLoads(
      browser,
      rate,
      { address: presetPath(seeded.key, view.view as Preset), boxes: "all" },
      async (load) => {
        const done = await ended(load);
        return {
          ...done,
          publication: publicationTask(
            await measuresOf(load.page, FIRST_SCREEN_PUBLICATION),
            done.record.longtask
          ),
          screen: await firstScreenOf(load.page),
          shape: view.view === "conversation" ? await pageShape(load.page) : null,
        };
      }
    );
    const prefix = `first-screen.${view.view}`;
    const paints = loads.map((load) => firstScreenPaint(load.screen));
    holdBound({
      bound: `${prefix}.paint-ms`,
      limit: FIRST_SCREEN_MS,
      rate,
      readings: paints.map((paint) => paint.reading),
    });
    holdBound({
      bound: `${prefix}.largest-contentful-paint-ms`,
      limit: FIRST_SCREEN_MS,
      rate,
      readings: loads.map((load) => largestContentfulPaint(load.record.lcp, load.end)),
    });
    holdBound({
      bound: `${prefix}.longest-task-ms`,
      limit: ACT_MS,
      rate,
      readings: loads.map((load) => longestTaskAfterViewRow(load.record)),
    });
    holdBound({
      bound: `${prefix}.layout-shift`,
      limit: LAYOUT_SHIFT,
      rate,
      readings: loads.map((load) => layoutShift(load.record.cls)),
    });
    printShifts(`${prefix}.layout-shift`, loads);
    // The longest task of the outline's whole tree's publication after its first screen's prefix
    // (load cut 4 of `t13`), read beside the bounds and held to none: `n/a` for a load that built
    // no prefix.
    printReading(
      readingLine({
        bound: `${FIRST_SCREEN_PUBLICATION}.${view.view}.longest-task-ms`,
        limit: FIRST_SCREEN_PUBLICATION_MS,
        rate,
        readings: loads.map((load) => load.publication),
      })
    );
    // Whether the typeface landed before the first screen was painted: a swap after it moves
    // the rows it wraps again.
    // Beside it, the font file's request and the new page's lazy chunk, each `start-end`, and the
    // end of the last script before the paint, so a later paint shows whether the font's fetch
    // stood in the chunks' way.
    for (const [at, load] of loads.entries()) {
      const fonts = load.record.fontsDone.map((time) => time.toFixed(0)).join(",");
      const paint = paints[at]?.reading ?? null;
      const spans = (name: RegExp) =>
        load.record.resource
          .filter((entry) => name.test(entry.name))
          .map((entry) => `${entry.startTime.toFixed(0)}-${entry.responseEnd.toFixed(0)}`)
          .join(",") || "none";
      const scriptEnds = load.record.resource
        .filter((entry) => /\.js(\?|$)/.test(entry.name))
        .map((entry) => entry.responseEnd)
        .filter((end) => paint === null || end <= paint);
      printReading(
        `${prefix}.typeface rate=${rate} load=${at + 1} fonts-done=${fonts || "none"} ` +
          `first-screen-paint=${paint ?? "none"} font=${spans(/\.woff2?(\?|$)/)} ` +
          `outline-chunk=${spans(/\/IssueOutlinePage-[^/]*\.js(\?|$)/)} ` +
          `scripts-done=${scriptEnds.length === 0 ? "none" : Math.max(...scriptEnds).toFixed(0)}`
      );
    }
    for (const [at, load] of loads.entries()) {
      const which = `load ${at + 1} of ${LOADS}`;
      if (load.shape !== null) {
        printReading(
          `page-shape.${view.view} rate=${rate} load=${at + 1} rows=${load.shape.rows} ` +
            `elements=${load.shape.elements} bytes=${load.shape.bytes}`
        );
      }
      expect
        .soft(
          paints[at]?.unpainted,
          `${which}: rows of the first screen whose first line has no Element Timing entry`
        )
        .toEqual([]);
      expect
        .soft(
          groupsUndrawn(load.record.boxes),
          `${which}: groups of boxes R3 holds that matched no element at this width`
        )
        .toEqual([]);
      // In short's rows and what stands under them, which Conversation and Spec draw at both
      // widths (decision 628): a group it drew no element of would hold no box to keep.
      if (view.view === "conversation" || view.view === "spec") {
        expect
          .soft(
            inShortUndrawn(load.record.boxes, loadWidth(testInfo) === 1440, view.view === "spec"),
            `${which}: groups of In short's boxes that matched no element at this width`
          )
          .toEqual([]);
      }
      expect
        .soft(
          boxesMoved(load.record, load.end).map(moveLine),
          `${which}: boxes that changed after their first drawing, outside the typeface's swap, ` +
            "before the load ended"
        )
        .toEqual([]);
    }
  });
}

// SLOW(>=2s): one load to read the typeface's address, then five cold loads with it held back 3 s.
test("a load with the typeface held back for 3 s moves nothing", async ({
  browser,
  loadSeeds,
}, testInfo) => {
  refuseASharedRun();
  test.setTimeout(LOAD_ROW_MS);
  const rate = loadCpuRate(testInfo.project.name);
  const seeded = await loadSeeds.shape();
  const address = presetPath(seeded.key, "conversation");
  const font = await oneLoad(browser, rate, { address, boxes: "none" }, async (load) => {
    await waitForLoadEnd(load.page, load.requests);
    return await typefaceAddress(load.page);
  });
  const loads = await fiveLoads(
    browser,
    rate,
    { address, boxes: "none", prepare: holdTypeface(font) },
    ended
  );
  holdBound({
    bound: "typeface-held.layout-shift",
    limit: LAYOUT_SHIFT,
    rate,
    readings: loads.map((load) => layoutShift(load.record.cls)),
  });
  printShifts("typeface-held.layout-shift", loads);
  for (const [at, load] of loads.entries()) {
    // A load whose typeface came on time read no held typeface, and would pass for nothing.
    const held = load.record.resource.find((entry) => entry.name === font);
    expect
      .soft(
        held === undefined ? null : held.responseEnd - held.startTime,
        `load ${at + 1} of ${LOADS}: the typeface's file ${font} was not answered ` +
          `${TYPEFACE_HOLD_MS} ms late`
      )
      .toBeGreaterThanOrEqual(TYPEFACE_HOLD_MS);
  }
});

/** Every act of either width, once: each project runs the rows of its own width's acts, and its
 *  `grepInvert` (`e2e/playwright.config.ts`) leaves out the row of the other width's act. */
const ACT_NAMES = [...new Set([...LOAD_ACTS[1440], ...LOAD_ACTS[390]].map((act) => act.name))];

for (const name of ACT_NAMES) {
  // SLOW(>=2s): five cold loads at the slowed rate, the act made at its first moment in each.
  test(actRowTitle(name), async ({ browser, loadSeeds }, testInfo) => {
    refuseASharedRun();
    test.setTimeout(LOAD_ROW_MS);
    const width = loadWidth(testInfo);
    const act = LOAD_ACTS[width].find((each) => each.name === name);
    if (act === undefined) {
      throw new Error(
        `${name} is no act at ${width} px, so ${testInfo.project.name} runs no row of it: its ` +
          "grepInvert in e2e/playwright.config.ts leaves this row out"
      );
    }
    const rate = loadCpuRate(testInfo.project.name);
    const seeded = await loadSeeds.shape();
    const loads = await fiveLoads(
      browser,
      rate,
      { address: actAddress(seeded.key, act), boxes: "none" },
      async ({ page, requests }) => {
        const made = await makeSteps(page, 0, act.steps, act.when);
        await waitForLoadEnd(page, requests);
        const record = await recordOf(page);
        const enter = record.acts[made.last]?.event?.timeStamp;
        let editorTask: number | null = null;
        if (act.kind === "edit") {
          expect(enter, "the load recorded a trusted Enter key").toBeDefined();
          const ready = await waitForMark(page, BLOCK_EDITOR_READY_MARK);
          const measures = await blockEditorMeasures(page, enter ?? Infinity, ready);
          expect(
            measures.length,
            "Enter found no block-editor-task measures before ready"
          ).toBeGreaterThan(0);
          editorTask = Math.max(...measures.map(({ duration }) => duration));
        }
        return { editorTask, last: made.last, record: await recordOf(page) };
      }
    );
    const prefix = `during-load.${boundWord(name)}`;
    if (act.kind === "edit") {
      holdBound({
        bound: `${prefix}.block-editor-task-ms`,
        limit: BLOCK_EDITOR_TASK_MS,
        rate,
        readings: loads.map((load) => load.editorTask),
      });
    }
    holdAct(
      prefix,
      rate,
      loads.map((load) => actReading(load.record, load.last))
    );
    printUnshown(
      prefix,
      loads.map((load) => ({ index: load.last, record: load.record }))
    );
    holdTasks(
      prefix,
      rate,
      loads.map((load) => load.record)
    );
  });
}

// SLOW(>=2s): five cold loads, each waited out and then every act of its width made once in it.
test(AFTER_LOAD_TITLE, async ({ browser, loadSeeds }, testInfo) => {
  refuseASharedRun();
  test.setTimeout(AFTER_LOAD_ROW_MS);
  const acts = afterLoadOrder(LOAD_ACTS[loadWidth(testInfo)]);
  const rate = loadCpuRate(testInfo.project.name);
  const seeded = await loadSeeds.shape();
  const read = async ({ page, requests }: OpenedLoad) => {
    await waitForLoadEnd(page, requests);
    const start = await waitForMark(page, BLOCK_EDITOR_START_MARK);
    // This instant is read on purpose: a load whose editor is ready already makes no act during
    // its build, so the row makes another load.
    if ((await readMark(page, BLOCK_EDITOR_READY_MARK)) !== null) return null;
    // Each act is made once the page has gone quiet again after the one before it.
    const settle = () => waitForLoadEnd(page, requests);
    const measured: number[] = [];
    // Each press on a view, with what Row 5's recorder read of it (`holdMoves`).
    const holds: {
      readonly act: string;
      readonly boxes: number;
      readonly held: boolean;
      readonly moves: readonly string[];
    }[] = [];
    let next = 0;
    for (const act of acts) {
      if (act.paging !== undefined) {
        await settle();
        const paging = act.paging;
        // The load has settled, so its drawn rows already determine whether the pager exists.
        const pages = await page.evaluate(
          (selector) => document.querySelector(selector) !== null,
          paging
        );
        if (!pages) {
          const message = `${act.name} not made: no paging control drawn (${paging})`;
          printReading(message);
          expect.soft(pages, message).toBe(true);
          measured.push(-1);
          continue;
        }
      }
      // This load has just gone quiet. Waiting for quiet again here would wait out the very
      // work the first act must overlap as soon as its imports send a request. A press on a view
      // starts the recorder of the header's and the stage's boxes once the page is quiet, just
      // before the press (`watchHoldBoxes`).
      const watches = act.kind === "view" && measured.length > 0;
      // The press's own step, which the recorder reads the result of: a view's last step.
      const pressAt = next + act.steps.length - 1;
      const made = await makeSteps(
        page,
        next,
        act.steps,
        "now",
        measured.length === 0
          ? undefined
          : watches
            ? async () => {
                await settle();
                await watchHoldBoxes(page, pressAt);
              }
            : settle
      );
      if (measured.length === 0) {
        const firstAt = (await recordOf(page)).acts[next]?.event?.timeStamp;
        // A mark once written stays, and the first act came before this read, so a mark still
        // absent here came after that act.
        const ready = await readMark(page, BLOCK_EDITOR_READY_MARK);
        // Event time, not the time Playwright came back: a fast build may win this race.
        if (firstAt === undefined || firstAt < start || (ready !== null && firstAt >= ready)) {
          return null;
        }
      }
      measured.push(made.last);
      if (watches) holds.push({ act: act.name, ...(await holdMoves(page)) });
      next = (await makeSteps(page, made.next, act.after, "now")).next;
    }
    await waitForLoadEnd(page, requests);
    return { holds, measured, record: await recordOf(page) };
  };
  const loads: NonNullable<Awaited<ReturnType<typeof read>>>[] = [];
  for (let run = 1; run <= LOADS; run += 1) {
    let tried: Awaited<ReturnType<typeof read>> = null;
    for (let attempt = 1; attempt <= 3 && tried === null; attempt += 1) {
      tried = await oneLoad(
        browser,
        rate,
        { address: presetPath(seeded.key, "conversation"), boxes: "none" },
        read
      );
      if (tried === null) {
        printReading(
          `after-load load=${run} attempt=${attempt}: first act missed block-editor-start to block-editor-ready`
        );
      }
    }
    if (tried === null) {
      throw new Error(
        `after-load load ${run}: the first act was not made during the block editor's work in three attempts`
      );
    }
    loads.push(tried);
  }
  for (const [at, act] of acts.entries()) {
    const prefix = `after-load.${boundWord(act.name)}`;
    holdAct(
      prefix,
      rate,
      loads.map((load) => actReading(load.record, load.measured[at] ?? -1))
    );
    printUnshown(
      prefix,
      loads.flatMap((load) => {
        const index = load.measured[at] ?? -1;
        return index === -1 ? [] : [{ index, record: load.record }];
      })
    );
  }
  // The header and the stage hold their boxes from a press's result to the frame that paints
  // what its hold let go (R3, rule 2 of the hold: the count's change after the view pressed has
  // drawn moves nothing), in every press that held; a press whose reads had all answered held
  // nothing, and the recorder read none of its boxes.
  for (const [at, load] of loads.entries()) {
    for (const hold of load.holds) {
      printReading(
        `after-load.hold-boxes rate=${rate} load=${at + 1} act="${hold.act}" held=${hold.held} ` +
          `boxes=${hold.boxes} moves=${hold.moves.length}`
      );
    }
    expect
      .soft(
        load.holds.flatMap((hold) => hold.moves.map((move) => `${hold.act}: ${move}`)),
        `load ${at + 1} of ${LOADS}: boxes of the header or the stage that changed after a ` +
          "press's result, up to the frame that paints what its hold let go"
      )
      .toEqual([]);
  }
  holdTasks(
    "after-load",
    rate,
    loads.map((load) => load.record)
  );
});

/** How long the Indent's row may take: five loads of Graph, each waited out, then the Indent made
 *  once the page is quiet again after its `Enter`, put back, its write's answer waited for, and
 *  the page waited out again. */
const INDENT_ROW_MS = 600_000;

/** How long the write that puts the Indent's node back may take to be answered. */
const MOVE_ANSWER_MS = 30_000;

/** The path of the write of a node's place that Graph sends for an Indent or an Outdent: the
 *  `PATCH` of a move (`PATCH /api/v1/issues/{key}/nodes/{id}`, the fast-changes part's R3 and
 *  R6). */
const NODE_MOVE_PATH = /^\/api\/v1\/issues\/[^/]+\/nodes\/[^/]+$/;

// SLOW(>=2s): five cold loads of Graph, each waited out, then an Indent made, put back and its
// write's answer waited for in each.
test(INDENT_TITLE, async ({ browser, loadSeeds }, testInfo) => {
  owedUnless(fastChangesGate);
  refuseASharedRun();
  test.setTimeout(INDENT_ROW_MS);
  const rate = loadCpuRate(testInfo.project.name);
  const seeded = await loadSeeds.shape();
  const loads = await fiveLoads(
    browser,
    rate,
    { address: presetPath(seeded.key, "graph"), boxes: "none" },
    async ({ page, requests }) => {
      // Each move of a node's place the page sends, in the order sent: the Tab's is the first.
      const moves: Request[] = [];
      page.on("request", (request) => {
        if (request.method() === "PATCH" && NODE_MOVE_PATH.test(new URL(request.url()).pathname)) {
          moves.push(request);
        }
      });
      await waitForLoadEnd(page, requests);
      // The Tab, the step measured, is made once the page has gone quiet again after the Enter,
      // as Row 5 makes each step it measures after its first act.
      const made = await makeSteps(page, 0, AFTER_LOAD_INDENT.steps, "now", () =>
        waitForLoadEnd(page, requests)
      );
      // Untimed, `after`'s first step, Shift+Tab, puts the node back, and the row waits for its
      // write's answer, a move sent after the Tab's, set before the key so it cannot be missed,
      // and then `after`'s Escape leaves the row's text.
      const [, putBack] = await Promise.all([
        page.waitForResponse((response) => moves.indexOf(response.request()) > 0, {
          timeout: MOVE_ANSWER_MS,
        }),
        makeSteps(page, made.next, AFTER_LOAD_INDENT.after.slice(0, 1), "now"),
      ]);
      await makeSteps(page, putBack.next, AFTER_LOAD_INDENT.after.slice(1), "now");
      await waitForLoadEnd(page, requests);
      return { last: made.last, record: await recordOf(page) };
    }
  );
  holdAct(
    "indent",
    rate,
    loads.map((load) => actReading(load.record, load.last))
  );
  printUnshown(
    "indent",
    loads.map((load) => ({ index: load.last, record: load.record }))
  );
  holdTasks(
    "indent",
    rate,
    loads.map((load) => load.record)
  );
});

// SLOW(>=2s): five cold loads of Conversation, each waited through its room's first sync and build.
test("the block editor is made ready after the load in tasks of 100 ms or less", async ({
  browser,
  loadSeeds,
}, testInfo) => {
  refuseASharedRun();
  test.setTimeout(LOAD_ROW_MS);
  const rate = loadCpuRate(testInfo.project.name);
  const seeded = await loadSeeds.shape();
  const loads = await fiveLoads(
    browser,
    rate,
    { address: presetPath(seeded.key, "conversation"), boxes: "all" },
    async ({ page, requests }) => {
      const end = await waitForLoadEnd(page, requests);
      const start = await waitForMark(page, BLOCK_EDITOR_START_MARK);
      const ready = await waitForMark(page, BLOCK_EDITOR_READY_MARK);
      await page.evaluate(
        () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()))
      );
      const record = await recordOf(page);
      return { end, start, ready, record, spans: requests.spans(record.timeOrigin) };
    }
  );
  holdBound({
    bound: "block-editor-ready.longest-task-ms",
    rate,
    limit: BLOCK_EDITOR_TASK_MS,
    readings: loads.map(({ record, end, ready }) =>
      longestTaskInWindow(record.longtask, end, ready)
    ),
  });
  for (const [i, { end, start, ready, record, spans }] of loads.entries()) {
    const label = `block-editor-ready rate=${rate} load=${i + 1}`;
    printReading(`${label} end-to-ready-ms=${(ready - end).toFixed(1)}`);
    expect
      .soft(start, `${label}: block-editor-start was before load end`)
      .toBeGreaterThanOrEqual(end);
    expect.soft(ready, `${label}: block-editor-ready preceded start`).toBeGreaterThan(start);
    const sockets = spans.filter(({ kind, url }) => kind === "websocket" && isRoomSocket(url));
    expect.soft(sockets, `${label}: exactly one room socket opened`).toHaveLength(1);
    expect
      .soft(sockets[0]?.start, `${label}: room opened after load end`)
      .toBeGreaterThanOrEqual(end);
    expect.soft(sockets[0]?.start, `${label}: room opened by ready`).toBeLessThanOrEqual(ready);
    const paths = spans.filter(
      (span) => span.kind === "request" && span.start >= end && span.start <= ready
    );
    expect
      .soft(forbiddenReadsIn(paths.map(({ url }) => url)), `${label}: forbidden reads before ready`)
      .toEqual([]);
    expect
      .soft(
        boxesMoved(record, ready)
          .filter((move) => move.at >= end)
          .map(moveLine),
        `${label}: boxes moved between load end and ready`
      )
      .toEqual([]);
  }
});

// SLOW(>=2s): five to ten cold loads of Conversation at the slowed rate, a fold made in each at the
// end of the drawn outline while rows below are still to come, each waited out to its end.
test("a fold during the load moves no row in view", async ({ browser, loadSeeds }, testInfo) => {
  refuseASharedRun();
  test.setTimeout(LOAD_ROW_MS);
  const rate = loadCpuRate(testInfo.project.name);
  const seeded = await loadSeeds.shape();
  // A load whose fold had no row drawn below it before the load ended folded after the last slice
  // and tested nothing: it is no reading, and another load is made in its place. A fold that
  // pressed no row or heard no event (`below` null) is a reading, which its assertions fail.
  const { failure, loads, readings } = await untilReadings(
    () =>
      oneLoad(
        browser,
        rate,
        { address: presetPath(seeded.key, "conversation"), boxes: "all" },
        async ({ page, requests }) => {
          const made = await makeSteps(page, 0, [FOLD_AT_THE_END], "rows");
          const end = await waitForLoadEnd(page, requests);
          const below = await drawnBelow(page, made.last);
          return { below, end, last: made.last, record: await recordOf(page) };
        }
      ),
    (load) => load.below !== 0
  );
  for (const [at, { load, reading }] of loads.entries()) {
    const which = `load ${at + 1} of ${loads.length}`;
    const act = load.record.acts[load.last];
    const shown = act?.result ?? null;
    const folded = act?.aimed ?? null;
    const moves = shown === null ? [] : rowsMovedSince(load.record, shown, load.end);
    const place =
      shown === null || folded === null
        ? null
        : rowPlaceSince(load.record, folded, shown, load.end);
    const stood = place?.at ? `${place.at.x},${place.at.y}` : "none";
    printReading(
      `fold-at-the-end rate=${rate} load=${at + 1} reading=${reading ? "yes" : "no"} ` +
        `folded="${folded ?? "none"}" at=${stood} drawn-below=${load.below ?? "none"} ` +
        `rows-moved=${moves.length}`
    );
    if (!reading) continue;
    expect
      .soft(shown, `${which}: the fold at the end of the drawn outline showed no result`)
      .not.toBeNull();
    expect
      .soft(
        load.below ?? 0,
        `${which}: no row was drawn below the folded row after the fold, so the fold was not ` +
          "made while rows below were still to come"
      )
      .toBeGreaterThan(0);
    expect
      .soft(
        moves.map(moveLine),
        `${which}: rows in the viewport that changed their place from the fold's first frame ` +
          "to the end of the load"
      )
      .toEqual([]);
    expect
      .soft(
        place?.inView,
        `${which}: the folded row "${folded}" stood outside the viewport at the fold's first frame`
      )
      .toBe(true);
    expect
      .soft(
        place?.moved ?? [],
        `${which}: the places the folded row "${folded}" moved to after the fold's first frame`
      )
      .toEqual([]);
  }
  printReading(`fold-at-the-end rate=${rate} loads=${loads.length} readings=${readings.length}`);
  expect
    .soft(failure, `${LOADS} loads in which a row was drawn below the folded row before the end`)
    .toBeNull();
});

/** Prints one load's raw readings as one line of the run's log, `LOAD-CAPTURE <name> <json>`,
 *  which is cut into `e2e/__tests__/fixtures/load-readings/<name>.json`. */
function printCapture(name: string, capture: LoadCapture): void {
  console.log(`LOAD-CAPTURE ${name} ${JSON.stringify(capture)}`);
}

/** One load's raw readings once it has ended. */
async function captured(rate: number, { page, requests }: OpenedLoad): Promise<LoadCapture> {
  const end = await waitForLoadEnd(page, requests);
  const record = await recordOf(page);
  return {
    end,
    firstScreen: await firstScreenOf(page),
    rate,
    record,
    requests: requests.spans(record.timeOrigin),
  };
}

// SLOW(>=2s): up to four cold loads at the slowed rate, one with its typeface held back 3 s.
test("capture the raw readings of one load", async ({ browser, loadSeeds }, testInfo) => {
  test.skip(
    process.env.ISSUE_PAGE_LOAD_CAPTURE !== "1",
    "the capture runs only where ISSUE_PAGE_LOAD_CAPTURE=1, for the fixtures of load-readings.test.ts"
  );
  refuseASharedRun();
  test.setTimeout(LOAD_ROW_MS);
  const width = loadWidth(testInfo);
  const rate = loadCpuRate(testInfo.project.name);
  const seeded = await loadSeeds.shape();
  const address = presetPath(seeded.key, "conversation");
  printCapture(
    `conversation-${width}`,
    await oneLoad(browser, rate, { address, boxes: "all" }, (load) => captured(rate, load))
  );
  // The other two fixtures are one load each, at 1440 px.
  if (width !== 1440) return;
  const font = await oneLoad(browser, rate, { address, boxes: "none" }, async (load) => {
    await waitForLoadEnd(load.page, load.requests);
    return await typefaceAddress(load.page);
  });
  printCapture(
    "typeface-held-back",
    await oneLoad(browser, rate, { address, boxes: "all", prepare: holdTypeface(font) }, (load) =>
      captured(rate, load)
    )
  );
  // A press on a view whose read the page does not hold once the load has ended, so the press
  // sends that read and the next capture can hold a result that waits for it.
  printCapture(
    "view-press-read",
    await oneLoad(browser, rate, { address, boxes: "none" }, async (load) => {
      await waitForLoadEnd(load.page, load.requests);
      const sent = (await recordOf(load.page)).resource;
      const view = UNHELD_ORDER.find((each) => !viewReadSent(sent, seeded.key, each));
      const press = LOAD_ACTS[1440].find((act) => act.kind === "view" && act.view === view);
      if (view === undefined || press === undefined) {
        throw new Error(
          `the load of Conversation sent the read of every view the capture may press: ` +
            UNHELD_ORDER.join(", ")
        );
      }
      await makeSteps(load.page, 0, press.steps, "now");
      return await captured(rate, load);
    })
  );
});

/** The views the capture's press may choose, in the order it tries them, the first whose read the
 *  load did not send: Decisions, Plan and Verification, whose reads a load of Conversation sends
 *  where its issue's shape asks for them (`tree-read/view-read.tsx`); Graph, whose read is the
 *  whole tree; and Spec last, which at the base draws its first screen from Conversation's read
 *  before its own answers (`view-press-read.json` of the first capture). */
const UNHELD_ORDER = ["decisions", "plan", "verification", "graph", "spec"] as const;

/** Whether `resource` holds a read of `view`'s rows of issue `key`: the tree read with that
 *  `view`, Graph's tree read with no `view` and no `kind`, and for Decisions the decisions read
 *  too, which is one of the reads a load sends. */
function viewReadSent(
  resource: readonly ResourceEntry[],
  key: string,
  view: (typeof UNHELD_ORDER)[number]
): boolean {
  const issue = `/api/v1/issues/${encodeURIComponent(key)}`;
  return resource.some((entry) => {
    const url = new URL(entry.name);
    if (view === "decisions" && url.pathname === `${issue}/decisions`) return true;
    if (url.pathname !== `${issue}/tree`) return false;
    return view === "graph"
      ? !url.searchParams.has("view") && !url.searchParams.has("kind")
      : url.searchParams.get("view") === view;
  });
}

/** The rows a named load records, each by the group the recorder keeps it under and its name in
 *  the row's failures. */
interface NamedRows {
  readonly group: string;
  readonly name: string;
}

/** The one row a named load names. */
const THE_NAMED_ROW: readonly NamedRows[] = [{ group: NAMED_GROUP, name: "the named row" }];

/** Holds the five loads of a named row to R3 under `prefix`: at the first drawing of the rows
 *  each of `named` stands in the viewport under the header; each keeps its place and its size
 *  until the load has ended, but in a frame of the typeface's swap; and the layout shift is at
 *  most 0.1. */
function holdNamedRow(
  prefix: string,
  rate: number,
  loads: readonly { readonly end: number; readonly record: LoadRecord }[],
  named: readonly NamedRows[] = THE_NAMED_ROW
): void {
  holdBound({
    bound: `${prefix}.layout-shift`,
    limit: LAYOUT_SHIFT,
    rate,
    readings: loads.map((load) => layoutShift(load.record.cls)),
  });
  printShifts(`${prefix}.layout-shift`, loads);
  for (const [at, load] of loads.entries()) {
    const which = `load ${at + 1} of ${LOADS}`;
    const rows = load.record.frames.findIndex((frame) => frame.rows);
    const frame = load.record.frames[rows];
    for (const { group, name } of named) {
      const box = rows === -1 ? null : namedRowAt(load.record, rows, group);
      expect
        .soft(
          box !== null && frame !== undefined && underHeader(box, frame),
          `${which}: at the first drawing of the rows ${name} was ${
            box === null
              ? "not drawn"
              : `at ${box.y} px, outside the viewport under the header's foot at ${frame?.foot} px`
          }`
        )
        .toBe(true);
    }
    expect
      .soft(
        boxesMoved(load.record, load.end).map(moveLine),
        `${which}: ${named.map((row) => row.name).join(" or ")} changed its place or its size ` +
          "before the load ended"
      )
      .toEqual([]);
  }
}

// SLOW(>=2s): a load to find the last row, five cold loads of its address, five of an answered
// question's address, the seed of an ask that waits on the reader with its waits, and five cold
// loads of it.
test("a load draws the named row in the viewport at once and keeps it there", async ({
  browser,
  loadSeeds,
}, testInfo) => {
  refuseASharedRun();
  test.setTimeout(NAMED_ROW_MS);
  const rate = loadCpuRate(testInfo.project.name);
  const seeded = await loadSeeds.shape();
  // The last row the page draws once the load has ended, before any control of the paging rule
  // is pressed, named by its own address; where no address names that row, the last row before it
  // that one does, and the bound's name says which (`namedRow`).
  const named = await oneLoad(
    browser,
    rate,
    { address: presetPath(seeded.key, "conversation"), boxes: "none" },
    async (load) => {
      await waitForLoadEnd(load.page, load.requests);
      return namedRow(seeded.key, await outlineRows(load.page));
    }
  );
  const prefix = named.last ? "named-row.last-row" : "named-row.last-addressed-row";
  printReading(
    `${prefix} rate=${rate} row=${named.row.type}:${named.row.id} address=${named.address}`
  );
  holdNamedRow(
    prefix,
    rate,
    await fiveLoads(
      browser,
      rate,
      {
        address: named.address,
        boxes: "named",
        named: { selector: outlineRowSelector(named.row.id), text: null },
      },
      ended
    )
  );
  // An answered question of the seed's spec, named by its own address so the question and its
  // answer - the person's decision (root R4, decision 534) - both stand in the viewport: the case
  // part N's implementer measured on N's base (Job `e2e-rows-wbfwg`), where the asks read answered
  // first, and the page drew the question whole and folded it about a second later.
  const question = answeredQuestion(seeded.key, await listIssueAsks(seeded.key));
  if (question === null) {
    printReading(`named-row.answered-question rate=${rate} none`);
    expect
      .soft(
        question,
        "Row 2's third load has no question to name: the seed holds no answered question " +
          "written in its spec"
      )
      .not.toBeNull();
  } else {
    printReading(
      `named-row.answered-question rate=${rate} row=${question.named} ` +
        `address=${question.address}`
    );
    holdNamedRow(
      "named-row.answered-question",
      rate,
      await fiveLoads(
        browser,
        rate,
        {
          address: question.address,
          answer: { selector: question.answer, text: null },
          boxes: "named",
          named: { selector: question.question, text: null },
        },
        ended
      ),
      [
        { group: NAMED_GROUP, name: "the question" },
        { group: ANSWER_GROUP, name: "its answer" },
      ]
    );
  }
  // The root's rule for the first focus names the ask that waits on the reader.
  const waiting = await loadSeeds.waiting();
  const focused = presetPath(waiting.key, "conversation");
  printReading(
    `named-row.first-focus rate=${rate} row=ask:${waiting.waiting} "${WAITING_QUESTION}" ` +
      `address=${focused}`
  );
  holdNamedRow(
    "named-row.first-focus",
    rate,
    await fiveLoads(
      browser,
      rate,
      {
        address: focused,
        boxes: "named",
        named: {
          selector: '[data-issue-body] [data-node-row][data-node-type="ask"]',
          text: WAITING_QUESTION,
        },
      },
      ended
    )
  );
});
