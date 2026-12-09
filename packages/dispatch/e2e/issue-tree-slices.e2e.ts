/** @stack real the server stores every comment and supplies the outline's ordered rows */
import type { BrowserContext, Page, TestInfo } from "@playwright/test";
import { createComment, createIssue, createProject, listComments } from "./api";
import { nextFrames } from "./frames";
import {
  DESKTOP,
  focusRow,
  nodeRow,
  nodeRows,
  PHONE,
  rowBody,
  rowWords,
  tree,
} from "./issue-page-g";
import { expectActivePreset, focusedNodeId, nodeBodies, pickPreset } from "./issue-page-i";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { asUser } from "./users";

/** One animation frame of the outline's fill, as the page itself saw it. */
interface FillFrame {
  /** Whether the acknowledgment was drawn on screen in this frame. */
  readonly acknowledged: boolean;
  /** How many node rows the outline held in this frame. */
  readonly rows: number;
  /** The top of the tree's own box, so a failure can tell a move above the tree from one in it. */
  readonly treeTop: number | null;
  /** The page's scroll offset while this frame was drawn. */
  readonly scrollY: number;
  /** Each node row on screen in this frame, with the top of its own box as the frame paints it. */
  readonly visible: readonly { readonly id: string; readonly top: number }[];
  /** The pending line's box in this frame, or null where the outline drew none. */
  readonly line: Box | null;
  /** Each node row whose box crosses the pending line's box in this frame, with that box. */
  readonly covered: readonly ({ readonly id: string } & Box)[];
}

/** A box as `getBoundingClientRect` reads it. */
interface Box {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

/** One animation frame of a landing and of the key moves after it, as the page itself saw it. */
interface PlaceFrame {
  /** How many keys the reader had pressed by this frame. */
  readonly presses: number;
  /** The node id of the row that holds the focus, or null where no row does. */
  readonly focused: string | null;
  /** That row's box as the frame paints it, or null where no row holds the focus. */
  readonly box: { readonly bottom: number; readonly top: number } | null;
  /** Whether that row draws its body, which a row draws while it holds the focus. */
  readonly body: boolean;
  /** How many node rows the outline held in this frame. */
  readonly rows: number;
  /** The page's scroll offset while this frame was drawn. */
  readonly scrollY: number;
  /** The largest scroll offset this frame's layout permits, so the record shows a correction
   *  clamped by rows still standing at their skipped height. */
  readonly scrollMaximum: number;
  /** The box of the row the address names as the frame paints it, focused or not, or null
   *  where the outline has not drawn it. */
  readonly named: { readonly bottom: number; readonly top: number } | null;
  /** When the frame was sampled (`performance.now()`, from the navigation's start), on the clock
   *  the layout shifts' and the long tasks' own `startTime` reads. */
  readonly time: number;
  /** The rows next to the named row in the outline's order that this frame draws, on each side
   *  up to the first row not drawn yet: the first and the last of them, by their index in the
   *  outline, with the top of the first one's box and the foot of the last one's. Null where
   *  the named row is not drawn. */
  readonly run: {
    readonly bottom: number;
    readonly first: number;
    readonly last: number;
    readonly top: number;
  } | null;
  /** Whether the frame draws the page's view row (`[data-filter-row]`): R43 holds every
   *  main-thread task after its first draw to 200 ms. */
  readonly viewRow: boolean;
  /** Each node row on screen in this frame, with the top of its box as the frame paints it;
   *  read only before the first key, so empty in every later frame. */
  readonly visible: readonly { readonly id: string; readonly top: number }[];
}

/** One long task the browser reported (`longtask`: a task of more than 50 ms), on the clock the
 *  frames' `time` reads. */
interface LongTask {
  readonly duration: number;
  readonly startTime: number;
}

/** What the address/key row's sampler keeps of one page load. */
interface PlaceRecord {
  done: boolean;
  /** When the task that drew the outline's first row ran its microtasks, on the frames' clock,
   *  where the page also sets the User Timing mark `FIRST_ROWS_MARK`, by which a trace finds
   *  that task. Null until a row is drawn. */
  firstRowsAt: number | null;
  frames: PlaceFrame[];
  /** Whether this browser reports long tasks at all; where it does not, `tasks` is empty. */
  longTasks: boolean;
  shifts: Shift[];
  tasks: LongTask[];
}

/** One layout shift the browser reported: Layout Instability's `LayoutShift`, which the DOM
 *  types leave out. */
interface Shift {
  readonly hadRecentInput: boolean;
  /** What the shift moved: the node id of the row each moved box is in, with the box's tag, or
   *  the tag alone outside a row, followed by its attribute names, and the box before and after. */
  readonly sources: readonly {
    readonly current: Box;
    readonly node: string | null;
    readonly previous: Box;
  }[];
  readonly startTime: number;
  readonly value: number;
}

declare global {
  interface Window {
    __outlineFill?: FillFrame[];
    __outlinePlace?: PlaceRecord;
  }
}

const ROWS = 160;
/** The acknowledgment's words (`STATE_LINES.rows_drawing`), written out so the row reads the
 *  words a reader sees rather than the table it would share with the code. */
const ACKNOWLEDGMENT = "Drawing rows…";

// SLOW(>=2s): stores 160 complete comments, switches the real page to them under a throttled CPU,
// samples every frame of the fill, and finds and reads the last row.
test("the outline acknowledges its draw, fills across tasks without moving drawn rows, and keeps off-screen words findable @phone", async ({
  browser,
}, testInfo) => {
  const { key, rows: expected } = await storeRows("ROWS");
  const context = await asUser(browser, "alice");
  try {
    const { page, phone } = await throttledPage(context, testInfo);

    await page.goto(`/issues/${key}/plan`);
    await expectActivePreset(page, "Plan");
    await expect(
      nodeRows(page),
      "the starting view must draw none of the conversation rows"
    ).toHaveCount(0);

    // Sample the real surface once a frame, from the layout that frame paints: in a ResizeObserver
    // callback, which the browser runs after the animation-frame callbacks, after it has laid out
    // at its own height each `content-visibility: auto` row it first finds near the screen, and
    // before the paint (HTML's "update the rendering"). Read in an animation-frame callback, a row
    // drawn since the last frame stands at the 36 px of `contain-intrinsic-block-size: auto 36px`
    // (`web/src/styles.css`), and every row after it as if it were that tall, which no frame
    // paints. The browser calls resize observers in the order they were made, and the page's own
    // observers change what the frame paints: the pending line's (`IssueTree.tsx`'s
    // `useDrawingRows`) moves the line in its callback. So each frame's sample is read by an
    // observer made in that frame's animation-frame callback (`arm`), which the browser calls after
    // every observer the page made before it: its first report, of the root's size, comes in that
    // same frame, and its reads lay out what those callbacks changed. Nothing here holds
    // the page's timers, changes its clock or replaces its rows. Only the tree's own children are
    // read: the first one on screen by a binary search, then each after it while it is on screen,
    // so no row's descendants are laid out for the sample.
    await page.evaluate(
      ({ acknowledgment, total }) => {
        const frames: FillFrame[] = [];
        window.__outlineFill = frames;
        const root = document.documentElement;
        let settled = 0;
        const read = (sample: ResizeObserver): void => {
          sample.disconnect();
          const outline = document.querySelector('[data-issue-body] [role="tree"]');
          const items = outline === null ? [] : [...outline.children];
          let low = 0;
          let high = items.length - 1;
          let first = items.length;
          while (low <= high) {
            const middle = (low + high) >> 1;
            if ((items[middle]?.getBoundingClientRect().bottom ?? 0) > 0) {
              first = middle;
              high = middle - 1;
            } else {
              low = middle + 1;
            }
          }
          const visible: { id: string; top: number }[] = [];
          for (let at = first; at < items.length; at += 1) {
            const item = items[at];
            if (item === undefined) break;
            const { top } = item.getBoundingClientRect();
            if (top >= innerHeight) break;
            const id = item.getAttribute("data-node-id");
            if (item.hasAttribute("data-node-row") && id !== null) visible.push({ id, top });
          }
          const line = document.querySelector("[data-row-paint-pending]");
          const box = line?.getBoundingClientRect();
          const acknowledged =
            line?.textContent === acknowledgment &&
            box !== undefined &&
            box.height > 0 &&
            box.bottom > 0 &&
            box.top < innerHeight;
          const rows = items.filter((item) => item.hasAttribute("data-node-row")).length;
          // Every row whose box crosses the line's, by more than half a pixel each way, on or off
          // the screen: the rows from the first whose foot lies below the line's top, found by a
          // binary search, to the last whose top lies above the line's foot.
          const covered: ({ id: string } & Box)[] = [];
          if (box !== undefined) {
            let below = items.length;
            let from = 0;
            let to = items.length - 1;
            while (from <= to) {
              const middle = (from + to) >> 1;
              if ((items[middle]?.getBoundingClientRect().bottom ?? 0) > box.top) {
                below = middle;
                to = middle - 1;
              } else {
                from = middle + 1;
              }
            }
            for (let at = below; at < items.length; at += 1) {
              const item = items[at];
              if (item === undefined) break;
              const row = item.getBoundingClientRect();
              if (row.top >= box.bottom) break;
              const id = item.getAttribute("data-node-id");
              const across = Math.min(row.right, box.right) - Math.max(row.left, box.left);
              const down = Math.min(row.bottom, box.bottom) - Math.max(row.top, box.top);
              if (item.hasAttribute("data-node-row") && id !== null && across > 0.5 && down > 0.5) {
                const { bottom, left, right, top } = row;
                covered.push({ bottom, id, left, right, top });
              }
            }
          }
          frames.push({
            acknowledged,
            covered,
            line:
              box === undefined
                ? null
                : { bottom: box.bottom, left: box.left, right: box.right, top: box.top },
            rows,
            scrollY,
            treeTop: outline?.getBoundingClientRect().top ?? null,
            visible,
          });
          settled = rows === total && line === null ? settled + 1 : 0;
          if (settled < 2 && frames.length < 5000) requestAnimationFrame(arm);
        };
        function arm(): void {
          const sample = new ResizeObserver(() => read(sample));
          sample.observe(root);
        }
        requestAnimationFrame(arm);
      },
      { acknowledgment: ACKNOWLEDGMENT, total: ROWS }
    );
    await pickPreset(page, "Conversation");
    await expect(nodeRows(page)).toHaveCount(ROWS);
    await expect(page.locator("[data-row-paint-pending]")).toHaveCount(0);
    await nextFrames(page);
    await nextFrames(page);
    const frames = await page.evaluate(() => window.__outlineFill ?? []);
    await testInfo.attach("outline-fill-frames", {
      body: JSON.stringify(frames, null, 2),
      contentType: "application/json",
    });

    const acknowledgedFirst = frames.findIndex((frame) => frame.acknowledged && frame.rows === 0);
    const firstRows = frames.findIndex((frame) => frame.rows > 0);
    expect(firstRows, "the sampler saw no row drawn").toBeGreaterThanOrEqual(0);
    expect(
      acknowledgedFirst,
      "the acknowledgment must be on screen in a frame before any row of the draw"
    ).toBeGreaterThanOrEqual(0);
    expect(acknowledgedFirst).toBeLessThan(firstRows);
    const partial = frames.filter((frame) => frame.rows > 0 && frame.rows < ROWS);
    expect(
      partial.length,
      "a partial draw must reach a frame before the last batch"
    ).toBeGreaterThan(0);
    expect(
      partial.some((frame) => frame.visible.length > 0),
      "a partial frame must hold a row on screen for the geometry check to read"
    ).toBe(true);
    expect(
      partial.every((frame) => frame.scrollY === 0),
      "the geometry case must run at the page's top, where scroll anchoring cannot hide a shift"
    ).toBe(true);
    // The pending line covers no row in any frame that holds it beside a drawn row.
    const besideRows = frames.filter((frame) => frame.line !== null && frame.rows > 0);
    expect(
      besideRows.length,
      "no sampled frame held the pending line beside a drawn row"
    ).toBeGreaterThan(0);
    expect(
      besideRows.flatMap((frame) =>
        frame.covered.map((row) => ({ line: frame.line, row, rows: frame.rows }))
      ),
      "the pending line covered a drawn row"
    ).toEqual([]);
    await expect(tree(page)).toHaveAttribute("aria-busy", "false");

    // Where the page lands the focus, and so where a body is open. On the desktop the press leaves
    // the focus nobody's, and the page lands it on the first row, whose body opens with it; that
    // row is to be drawn with its body from its first draw, so the rows drawn below it never move.
    // On the phone the press keeps the focus on the view's control, so no body opens at all.
    const firstRow = expected[0];
    if (firstRow === undefined) throw new Error("the fixture has no first row");
    if (phone) {
      await expect(nodeBodies(page), "the phone's press opened a row's body").toHaveCount(0);
    } else {
      const landed = nodeRow(page, firstRow.id);
      await expect(landed, "the desktop press landed the focus on no first row").toBeFocused();
      await expect(nodeBodies(page), "a body other than the first row's is open").toHaveCount(1);
      await expect(rowBody(landed)).toHaveCount(1);
    }
    // No row the reader could see while later rows were still arriving moved by the time the
    // draw had finished.
    const seen = [...new Set(partial.flatMap((frame) => frame.visible.map(({ id }) => id)))];
    const finalTops = await page.evaluate(
      (ids) =>
        Object.fromEntries(
          ids.map((id) => [
            id,
            document
              .querySelector(`[data-issue-body] [data-node-row][data-node-id="${CSS.escape(id)}"]`)
              ?.getBoundingClientRect().top ?? null,
          ])
        ),
      seen
    );
    const moved = partial.flatMap((frame, index) =>
      frame.visible
        .filter(({ id, top }) => {
          const last = finalTops[id];
          return last === null || last === undefined || Math.abs(last - top) > 0.5;
        })
        .map(({ id, top }) => ({ final: finalTops[id], id, partialFrame: index, top }))
    );
    expect(moved, "a row drawn on screen moved while later rows were drawn").toEqual([]);

    const drawn = await nodeRows(page).evaluateAll((rows) =>
      rows.map((row) => ({
        body: row.querySelector("[data-node-words]")?.textContent,
        id: row.getAttribute("data-node-id"),
      }))
    );
    expect(drawn, "no text or row may be dropped or reordered").toEqual(expected);
    const last = expected.at(-1);
    if (last === undefined) throw new Error("the fixture has no last row");
    const lastRow = nodeRow(page, last.id);
    const distant = await rowWords(lastRow).evaluate((words) => ({
      complete: words.textContent,
      skipped: words.checkVisibility({ contentVisibilityAuto: true }) === false,
    }));
    expect(distant.complete).toBe(last.body);
    expect(
      distant.skipped,
      "the off-screen words must remain in the document without being laid out"
    ).toBe(true);

    // The browser's own find, `window.find`, which no standard defines and the DOM types leave
    // out: read from the window and called on it, and the row fails where the browser has none.
    // It stands in for the find bar, which Playwright cannot drive. What it leaves is read in the
    // task that called it: the selection, the rows its two ends are in, whether the last row is
    // on screen, and whether its words are laid out.
    const marker = `Tail marker ${ROWS}.`;
    const find = await page.evaluate(
      ({ id, text }) => {
        const call: unknown = Reflect.get(window, "find");
        if (typeof call !== "function") throw new Error("this browser has no window.find");
        const found = Reflect.apply(call, window, [text]) === true;
        const selection = getSelection();
        const rowOf = (end: Node | null | undefined) =>
          (end instanceof Element ? end : (end?.parentElement ?? null))
            ?.closest("[data-node-row]")
            ?.getAttribute("data-node-id") ?? null;
        const row = document.querySelector(
          `[data-issue-body] [data-node-row][data-node-id="${CSS.escape(id)}"]`
        );
        const box = row?.getBoundingClientRect();
        return {
          found,
          inView: box !== undefined && box.bottom > 0 && box.top < innerHeight,
          laidOut:
            row?.querySelector("[data-node-words]")?.checkVisibility({
              contentVisibilityAuto: true,
            }) === true,
          rows: [rowOf(selection?.anchorNode), rowOf(selection?.focusNode)],
          selected: selection?.toString() ?? null,
        };
      },
      { id: last.id, text: marker }
    );
    expect(
      find,
      "the browser's own find must select the marker in the last row, on screen and laid out"
    ).toEqual({
      found: true,
      inView: true,
      laidOut: true,
      rows: [last.id, last.id],
      selected: marker,
    });
    await focusRow(page, last.id);
    await expect(rowWords(lastRow)).toHaveText(last.body);
    const visible = await rowWords(lastRow).evaluate((words) => ({
      height: words.getBoundingClientRect().height,
      horizontalOverflow: words.scrollWidth > words.clientWidth,
      skipped: words.checkVisibility({ contentVisibilityAuto: true }) === false,
    }));
    expect(visible.skipped).toBe(false);
    expect(visible.height).toBeGreaterThan(36);
    expect(visible.horizontalOverflow).toBe(false);
    await expect(tree(page).locator('[data-node-row][tabindex="0"]')).toHaveCount(1);
  } finally {
    await context.close();
  }
});

/** The row the address names, far down the outline: the 120th of `ROWS`. */
const NAMED = 120;
/** How many rows `k` moves the focus up from the named row, before `j` moves it down twice as
 *  many, past the named row. */
const MOVES = 8;
/** How far, in px, a row placed on screen may stand from its place in a later frame. */
const STILL = 2;
/** The User Timing mark the sampler sets in the task that draws the outline's first row, by
 *  which a trace of the run finds that task. */
const FIRST_ROWS_MARK = "outline-first-rows";
/** How far, in ms, past either end of a long task's reported interval the first-row mark may
 *  stand and still be read as inside it. A `longtask` entry's `duration` is whole milliseconds
 *  short of the task (a traced task of 1,050.6 ms reported as 1,050), and its `startTime` and
 *  the mark are coarsened, so a mark set in the task's own microtasks has stood 0.1 and 0.5 ms
 *  past the end its entry reports. */
const LONG_TASK_SLACK = 2;

// SLOW(>=2s): stores 160 complete comments, opens the real page at the 120th one's address under
// a throttled CPU, samples every frame while 24 keys move the focus, and reads each frame's place.
test("a row an address or a key places on screen stays at its place while the rows around it are drawn @phone", async ({
  browser,
}, testInfo) => {
  let context: BrowserContext | undefined;
  let surface: ThrottledPage | undefined;
  let captured: PlaceRecord | null | undefined;
  // What failed while the diagnostics were kept or the page closed: it fails a run that passed,
  // and a run that failed keeps its own failure, with these only noted beside it.
  const errors: unknown[] = [];
  const readPlace = () => {
    const sampled = window.__outlinePlace;
    if (sampled === undefined) return null;
    sampled.done = true;
    return sampled;
  };
  try {
    const { key, rows } = await storeRows("LAND");
    const at = NAMED - 1;
    const named = rows[at];
    if (named === undefined) throw new Error("the fixture has no named row");
    const moves = [
      ...rows
        .slice(at - MOVES, at)
        .reverse()
        .map(({ id }) => ({ id, press: "k" })),
      ...rows.slice(at - MOVES + 1, at + MOVES + 1).map(({ id }) => ({ id, press: "j" })),
    ];
    context = await asUser(browser, "alice");
    surface = await throttledPage(context, testInfo);
    const { page, phone } = surface;
    // Sample every frame from the load on, from the layout that frame paints, as the fill's row
    // above does: in a ResizeObserver callback on the root, observed afresh in each
    // animation-frame callback. Each sample reads the row that holds the focus and its box, the
    // named row's box, the run of drawn rows around it in the outline's order and every row on
    // screen. A layout-shift observer keeps every shift the browser reports, with what it moved,
    // and a long-task observer every task of more than 50 ms. A mutation observer notes the task
    // that draws the first row, with a User Timing mark. A key counts from its keydown on, heard
    // on the window before any listener of the page's.
    await page.addInitScript(
      ({ mark, namedId, order }: { mark: string; namedId: string; order: readonly string[] }) => {
        if (window !== window.top) return;
        const longTasks = PerformanceObserver.supportedEntryTypes.includes("longtask");
        const place: PlaceRecord = {
          done: false,
          firstRowsAt: null,
          frames: [],
          longTasks,
          shifts: [],
          tasks: [],
        };
        window.__outlinePlace = place;
        const boxOf = (rect: DOMRectReadOnly) => ({
          bottom: rect.bottom,
          left: rect.left,
          right: rect.right,
          top: rect.top,
        });
        const nameOf = (node: Node | null | undefined) => {
          const element = node instanceof Element ? node : (node?.parentElement ?? null);
          if (element === null) return null;
          const tag = element.tagName.toLowerCase();
          const row = element.closest("[data-node-id]")?.getAttribute("data-node-id");
          const name = row === undefined || row === null ? tag : `${row} ${tag}`;
          const attributes = element
            .getAttributeNames()
            .map((attribute) => `[${attribute}]`)
            .join("");
          return `${name}${attributes}`;
        };
        new PerformanceObserver((list) => {
          for (const entry of list.getEntries()) {
            // `LayoutShift.sources`, which the DOM types leave out.
            const sources = (Reflect.get(entry, "sources") ?? []) as readonly {
              readonly currentRect: DOMRectReadOnly;
              readonly node: Node | null;
              readonly previousRect: DOMRectReadOnly;
            }[];
            place.shifts.push({
              hadRecentInput: Reflect.get(entry, "hadRecentInput") === true,
              sources: sources.map((source) => ({
                current: boxOf(source.currentRect),
                node: nameOf(source.node),
                previous: boxOf(source.previousRect),
              })),
              startTime: entry.startTime,
              value: Number(Reflect.get(entry, "value")),
            });
          }
        }).observe({ buffered: true, type: "layout-shift" });
        if (longTasks) {
          new PerformanceObserver((list) => {
            for (const { duration, startTime } of list.getEntries()) {
              place.tasks.push({ duration, startTime });
            }
          }).observe({ buffered: true, type: "longtask" });
        }
        // A mutation observer's callback runs in the microtasks of the task that changed the
        // document, so the first one that finds a row is in the task that drew it.
        const firstRows = new MutationObserver(() => {
          if (document.querySelector("[data-issue-body] [data-node-row]") === null) return;
          firstRows.disconnect();
          place.firstRowsAt = performance.now();
          performance.mark(mark);
        });
        firstRows.observe(document, { childList: true, subtree: true });
        let presses = 0;
        window.addEventListener(
          "keydown",
          () => {
            presses += 1;
          },
          { capture: true }
        );
        const namedAt = order.indexOf(namedId);
        const sample = new ResizeObserver(() => {
          sample.disconnect();
          const row = document.activeElement?.closest("[data-issue-body] [data-node-row]") ?? null;
          const box = row?.getBoundingClientRect();
          const drawn = new Map<string, Element>();
          for (const element of document.querySelectorAll("[data-issue-body] [data-node-row]")) {
            const id = element.getAttribute("data-node-id");
            if (id !== null) drawn.set(id, element);
          }
          const namedBox = drawn.get(namedId)?.getBoundingClientRect();
          // The rows drawn around the named row in the outline's order: a row not drawn yet is
          // not in the document, so the document's own order cannot tell where a run ends.
          let run: PlaceFrame["run"] = null;
          if (namedBox !== undefined) {
            let first = namedAt;
            while (first > 0 && drawn.has(order[first - 1] ?? "")) first -= 1;
            let last = namedAt;
            while (last < order.length - 1 && drawn.has(order[last + 1] ?? "")) last += 1;
            const top = drawn.get(order[first] ?? "")?.getBoundingClientRect().top;
            const bottom = drawn.get(order[last] ?? "")?.getBoundingClientRect().bottom;
            if (top !== undefined && bottom !== undefined) run = { bottom, first, last, top };
          }
          // The rows on screen, read until the first key: the keys move rows on purpose.
          const visible: { id: string; top: number }[] = [];
          for (const [id, element] of drawn) {
            if (presses > 0) break;
            const { bottom, top } = element.getBoundingClientRect();
            if (bottom > 0 && top < innerHeight) visible.push({ id, top });
          }
          const scroller = document.scrollingElement;
          place.frames.push({
            body: (row?.querySelector("[data-node-body]") ?? null) !== null,
            box: box === undefined ? null : { bottom: box.bottom, top: box.top },
            focused: row?.getAttribute("data-node-id") ?? null,
            named: namedBox === undefined ? null : { bottom: namedBox.bottom, top: namedBox.top },
            presses,
            rows: drawn.size,
            run,
            scrollY,
            scrollMaximum:
              scroller === null ? 0 : Math.max(0, scroller.scrollHeight - scroller.clientHeight),
            time: performance.now(),
            viewRow: document.querySelector("[data-filter-row]") !== null,
            visible,
          });
          if (!place.done && place.frames.length < 20_000) requestAnimationFrame(watch);
        });
        // This script runs before the page's own parse, where the document may hold no root
        // element yet, and observing none throws: the root is read in each frame, and a frame
        // without one waits for the next.
        function watch(): void {
          const root: Element | null = document.documentElement;
          if (root === null) requestAnimationFrame(watch);
          else sample.observe(root);
        }
        requestAnimationFrame(watch);
      },
      { mark: FIRST_ROWS_MARK, namedId: named.id, order: rows.map(({ id }) => id) }
    );

    await page.goto(`/issues/${key}/comments/${named.id}`);
    await expect
      .poll(() => focusedNodeId(page), { message: "the address did not put the focus on its row" })
      .toBe(named.id);
    await expect(nodeRows(page)).toHaveCount(ROWS);
    await expect(page.locator("[data-row-paint-pending]")).toHaveCount(0);
    await framesPass(page);
    // The row by its own attribute, a selector the browser matches natively. The shared
    // `nodeRow` filters every row by a nested `:scope` selector, which Playwright's injected
    // script ran in the page's thread as one task of 504 ms at 1440 px and 973 ms at 390 px on
    // these 160 long rows, inside the window this row reads the page's tasks in.
    await expect(
      page.locator(`[data-issue-body] [data-node-row][data-node-id="${named.id}"]`)
    ).toBeInViewport();
    for (const { id, press } of moves) {
      await page.keyboard.press(press);
      await expect
        .poll(() => focusedNodeId(page), { message: `${press} did not move the focus to ${id}` })
        .toBe(id);
      await framesPass(page);
    }
    const place = await page.evaluate(readPlace);
    captured = place;
    if (place === null) throw new Error("the page ran no sampler");
    expect(place.frames.length, "the sampler recorded no frame").toBeGreaterThan(0);

    // The landing, in every frame from the first that draws any row, whether or not the named row
    // holds the focus yet: the named row is drawn, on screen, at the place the landing leaves it,
    // its top in the landing's last frame (R43: the row the address names is in the viewport at
    // the first drawing of the rows).
    const { inView, landedTop, landing, shift, viewport } = landingOf(place, phone);
    expect(landedTop, "no frame of the landing drew the named row").toBeDefined();
    expect(
      landing.filter(
        ({ named: box }) =>
          box === null || !inView(box) || Math.abs(box.top - (landedTop ?? 0)) > STILL
      ),
      "a frame that drew rows drew the named row nowhere, off screen, or away from its landing place"
    ).toEqual([]);
    // Nor does any other row on screen move from one frame of the landing to the next while
    // later slices draw the rows around it: a row drawn below goes under the drawn ones, and
    // what a row drawn above adds is scrolled back. The check reads at least one row beside the
    // named one, or it would pass with nothing compared.
    let compared = 0;
    const stirred: { id: string; time: number; top: number; was: number }[] = [];
    for (const [index, frame] of landing.entries()) {
      const before = new Map(landing[index - 1]?.visible.map(({ id, top }) => [id, top] as const));
      for (const { id, top } of frame.visible) {
        const was = before.get(id);
        if (was === undefined) continue;
        if (id !== named.id) compared += 1;
        if (Math.abs(top - was) > STILL) stirred.push({ id, time: frame.time, top, was });
      }
    }
    expect(
      compared,
      "no row beside the named one stood on screen in two frames of the landing"
    ).toBeGreaterThan(0);
    expect(
      stirred,
      "a row on screen moved from one frame to the next while the rows around it were drawn"
    ).toEqual([]);

    // Each phase - the landing, then each key - from the first frame that shows its row on
    // screen, holding the focus and drawing its body: in every later frame of the phase the row
    // still holds the focus, and its top stands within STILL px of that frame's.
    const moved = [named.id, ...moves.map(({ id }) => id)].flatMap((id, presses): Moved[] => {
      const frames = place.frames.filter((frame) => frame.presses === presses);
      const placed = frames.findIndex(
        (frame) =>
          frame.focused === id &&
          frame.body &&
          frame.box !== null &&
          frame.box.bottom > 0 &&
          frame.box.top < viewport
      );
      const top = frames[placed]?.box?.top;
      if (top === undefined) return [{ frame: null, id, placed: null, presses }];
      return frames
        .slice(placed)
        .filter(
          (frame) =>
            frame.focused !== id || frame.box === null || Math.abs(frame.box.top - top) > STILL
        )
        .map((frame) => ({ frame, id, placed: top, presses }));
    });
    expect(
      moved,
      "a row placed on screen moved, or lost the focus, while the rows around it were drawn"
    ).toEqual([]);
    expect(
      shift,
      "the cumulative layout shift of the load and the keys must stay at most 0.1"
    ).toBeLessThanOrEqual(0.1);
  } finally {
    const attach = async (name: string, record: unknown) => {
      try {
        await testInfo.attach(name, {
          body: JSON.stringify(record, null, 2),
          contentType: "application/json",
        });
      } catch (error) {
        errors.push(error);
      }
    };
    try {
      // Keep the successful path's read above. If an earlier assertion failed, retain what the
      // same sampler had recorded before the page is closed, without reading any new geometry.
      let unavailable = "the page ran no sampler";
      if (captured === undefined) {
        if (surface === undefined) {
          unavailable = "the throttled page was not available";
        } else {
          try {
            captured = await surface.page.evaluate(readPlace);
          } catch (error) {
            unavailable = `the page sampler could not be read: ${String(error)}`;
            errors.push(error);
          }
        }
      }
      const place = captured;
      const missing = { unavailable };
      await attach("outline-place-frames", place ?? missing);
      await attach(
        "outline-place-native-shifts",
        place === null || place === undefined ? missing : place.shifts
      );
      if (place === null || place === undefined || surface === undefined) {
        await attach("outline-place-summary", {
          ...missing,
          project: testInfo.project.name,
          rate: surface?.rate ?? null,
        });
      } else {
        const { phone, rate } = surface;
        const { inView, landedTop, landing, shift, viewport } = landingOf(place, phone);
        // Each run's own record, which a run repeated many times is read by: its largest shift with
        // no input of the reader's, where the named row stood in the first frame that drew any row
        // and where it landed, and how many frames drew rows before it first stood on screen. And
        // R43's figures: how long the task that drew the first row ran (the long tasks within
        // `LONG_TASK_SLACK` of its mark, below), the longest task from the view row's first draw on,
        // and how many frames from the first that drew a row, and how long from the navigation's
        // start, until the rows drawn around the named row first filled the screen and first held a
        // screen on each side of it. A side drawn to the outline's end holds all it can.
        let largest: Shift | undefined;
        for (const one of place.shifts) {
          if (!one.hadRecentInput && (largest === undefined || one.value > largest.value)) {
            largest = one;
          }
        }
        const firstInView = landing.findIndex((frame) => inView(frame.named));
        const { firstRowsAt } = place;
        const nearFirstRows =
          firstRowsAt === null
            ? []
            : place.tasks.filter(
                ({ duration, startTime }) =>
                  startTime - LONG_TASK_SLACK <= firstRowsAt &&
                  firstRowsAt <= startTime + duration + LONG_TASK_SLACK
              );
        const viewRowAt = place.frames.find((frame) => frame.viewRow)?.time ?? null;
        const end = ROWS - 1;
        const reached = (drawnFar: (frame: PlaceFrame) => boolean) => {
          const frames = landing.findIndex(drawnFar);
          const frame = landing[frames];
          return frame === undefined ? null : { at: frame.time, frames };
        };
        await attach("outline-place-summary", {
          cumulativeShift: shift,
          firstDrawnTop: landing[0]?.named?.top ?? null,
          firstRowsAt,
          // The longest long task near the first row's mark, and how it was matched: `one`;
          // `ambiguous`, several, the longest taken; `none`, no long task reported near it, so a
          // task of at most 50 ms; or the browser reports no long task, or drew no row.
          firstRowsTask:
            nearFirstRows.length === 0
              ? null
              : Math.max(...nearFirstRows.map(({ duration }) => duration)),
          firstRowsTaskCandidates: nearFirstRows,
          firstRowsTaskMatch:
            firstRowsAt === null
              ? "no first row"
              : !place.longTasks
                ? "no long-task reports"
                : nearFirstRows.length === 0
                  ? "none"
                  : nearFirstRows.length === 1
                    ? "one"
                    : "ambiguous",
          framesBeforeInView: firstInView === -1 ? landing.length : firstInView,
          landedTop: landedTop ?? null,
          largestShift: largest ?? null,
          longestTaskAfterViewRow:
            viewRowAt === null || !place.longTasks
              ? null
              : Math.max(
                  0,
                  ...place.tasks
                    .filter(({ duration, startTime }) => startTime + duration > viewRowAt)
                    .map(({ duration }) => duration)
                ),
          project: testInfo.project.name,
          rate,
          screenEachSide: reached(
            ({ named: box, run }) =>
              box !== null &&
              run !== null &&
              (run.first === 0 || box.top - run.top >= viewport) &&
              (run.last === end || run.bottom - box.bottom >= viewport)
          ),
          screenFilled: reached(
            ({ run }) =>
              run !== null &&
              (run.first === 0 || run.top <= 0) &&
              (run.last === end || run.bottom >= viewport)
          ),
          viewRowAt,
        });
      }
    } catch (error) {
      errors.push(error);
    } finally {
      try {
        await context?.close();
      } catch (error) {
        errors.push(error);
      }
    }
    if (errors.length > 0) {
      testInfo.annotations.push({
        description: errors.map(String).join("\n"),
        type: "outline-place-diagnostics",
      });
    }
  }
  // Reached only once the run itself passed: its own failure goes on from the finally above.
  if (errors.length > 0) {
    throw new AggregateError(errors, "could not retain the outline's diagnostics");
  }
});

/** A frame in which a row placed on screen stood away from its place or had lost the focus, or
 *  a phase in which no frame showed its row placed (`frame` and `placed` null). */
interface Moved {
  readonly frame: PlaceFrame | null;
  readonly id: string;
  /** The row's top in the frame that first showed it placed. */
  readonly placed: number | null;
  /** How many keys the phase comes after. */
  readonly presses: number;
}

/** A comment the fixture stores, in the order the outline draws it. */
interface StoredRow {
  readonly body: string;
  readonly id: string;
}

/** Stores `ROWS` complete comments of 35 sentences each on a new issue of a new project
 *  `project`, and checks that the real server holds every one of them, in order. */
async function storeRows(
  project: string
): Promise<{ readonly key: string; readonly rows: readonly StoredRow[] }> {
  await createProject({ key: project, name: "Outline rows" });
  const issue = await createIssue({ project, title: "Read every row in order" });
  const rows: StoredRow[] = [];
  for (let index = 0; index < ROWS; index += 1) {
    const body = `Row ${index + 1}. ${"These are the complete words of this conversation entry. ".repeat(35)}Tail marker ${index + 1}.`;
    const comment = await createComment(issue.key, { body }, { as: "user", login: "alice" });
    rows.push({ body, id: comment.id });
  }
  const stored = await listComments(issue.key);
  expect(
    stored.map(({ id, body }) => ({ body, id })),
    "the real server must hold the whole fixture"
  ).toEqual(rows);
  return { key: issue.key, rows };
}

/** The page and CPU rate used by a native outline row. */
interface ThrottledPage {
  readonly page: Page;
  readonly phone: boolean;
  readonly rate: number;
}

/** Opens a page of the new issue page for `context` at the project's size, under its CPU rate:
 *  1440 by 900 px at 2 times slower on the desktop, 390 by 844 px at 4 times on the phone. The
 *  rate is returned too, so that a run's own record says which one it ran at. */
async function throttledPage(context: BrowserContext, testInfo: TestInfo): Promise<ThrottledPage> {
  await withIssuePage(context, "alice");
  const page = await context.newPage();
  const phone = testInfo.project.name === "iphone";
  await page.setViewportSize(phone ? PHONE : DESKTOP);
  const session = await context.newCDPSession(page);
  const rate = phone ? 4 : 2;
  await session.send("Emulation.setCPUThrottlingRate", { rate });
  return { page, phone, rate };
}

/** Lets six animation frames pass, in which the rows around a row just placed are drawn. */
async function framesPass(page: Page): Promise<void> {
  for (let pair = 0; pair < 3; pair += 1) await nextFrames(page);
}

/** The cumulative layout shift of `shifts` as Core Web Vitals reads it: the largest sum of the
 *  shifts with no recent input in a window of at most 5 s whose shifts stand under 1 s apart. */
function cumulativeShift(shifts: readonly Shift[]): number {
  let largest = 0;
  let sum = 0;
  let first = 0;
  let last = Number.NEGATIVE_INFINITY;
  for (const shift of [...shifts].sort((a, b) => a.startTime - b.startTime)) {
    if (shift.hadRecentInput) continue;
    if (shift.startTime - last >= 1000 || shift.startTime - first >= 5000) {
      sum = 0;
      first = shift.startTime;
    }
    sum += shift.value;
    last = shift.startTime;
    largest = Math.max(largest, sum);
  }
  return largest;
}

/** What the landing's checks and its record both read of a run: the viewport's height, the frames
 *  of the landing - every frame before the first key that drew any row - the named row's top in
 *  the last of them, whether a box stands on screen, and the run's cumulative layout shift. */
function landingOf(
  place: PlaceRecord,
  phone: boolean
): {
  readonly inView: (box: PlaceFrame["named"]) => boolean;
  readonly landedTop: number | undefined;
  readonly landing: readonly PlaceFrame[];
  readonly shift: number;
  readonly viewport: number;
} {
  const viewport = (phone ? PHONE : DESKTOP).height;
  const landing = place.frames.filter((frame) => frame.presses === 0 && frame.rows > 0);
  return {
    inView: (box) => box !== null && box.bottom > 0 && box.top < viewport,
    landedTop: landing.at(-1)?.named?.top,
    landing,
    shift: cumulativeShift(place.shifts),
    viewport,
  };
}
