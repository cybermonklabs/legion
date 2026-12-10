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
  /** The box of the row the address names as the frame paints it, focused or not, or null
   *  where the outline has not drawn it. */
  readonly named: { readonly bottom: number; readonly top: number } | null;
  /** When the frame was sampled (`performance.now()`, from the navigation's start), on the clock
   *  the layout shifts' own `startTime` reads. */
  readonly time: number;
  /** Each node row on screen in this frame, with the top of its box as the frame paints it;
   *  read only before the first key, so empty in every later frame. */
  readonly visible: readonly { readonly id: string; readonly top: number }[];
}

/** What the address/key row's sampler keeps of one page load. */
interface PlaceRecord {
  done: boolean;
  frames: PlaceFrame[];
  /** Each long animation frame (`long-animation-frame`, over 50 ms) from the load on, with the
   *  scripts it ran, so a task that kept a frame or a key waiting is named by its source - its
   *  file, function and character position, which the build's source map turns into a line of
   *  source. Empty where the browser records none of them. */
  longFrames: LongFrame[];
  shifts: Shift[];
}

/** One long animation frame the browser reported, which the DOM types leave out. */
interface LongFrame {
  readonly blockingDuration: number;
  readonly duration: number;
  readonly renderStart: number;
  readonly scripts: readonly {
    readonly duration: number;
    readonly executionStart: number;
    readonly forcedStyleAndLayoutDuration: number;
    readonly invoker: string;
    readonly invokerType: string;
    readonly sourceCharPosition: number;
    readonly sourceFunctionName: string;
    readonly sourceURL: string;
    readonly startTime: number;
  }[];
  readonly startTime: number;
  readonly styleAndLayoutStart: number;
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
    // observers change what the frame paints: the pending line's (`row-paint-layout.tsx`'s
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
          // The first of the tree's children whose foot lies below `edge`, by a binary search
          // over them, since they stand in order down the page; `items.length` where none does.
          const firstBelow = (edge: number): number => {
            let low = 0;
            let high = items.length - 1;
            let found = items.length;
            while (low <= high) {
              const middle = (low + high) >> 1;
              if ((items[middle]?.getBoundingClientRect().bottom ?? 0) > edge) {
                found = middle;
                high = middle - 1;
              } else {
                low = middle + 1;
              }
            }
            return found;
          };
          const visible: { id: string; top: number }[] = [];
          for (let at = firstBelow(0); at < items.length; at += 1) {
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
          // the screen: the rows from the first whose foot lies below the line's top
          // (`firstBelow`) to the last whose top lies above the line's foot.
          const covered: ({ id: string } & Box)[] = [];
          if (box !== undefined) {
            for (let at = firstBelow(box.top); at < items.length; at += 1) {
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
    // The draw has ended and its final frames have passed; read the recorded fill, not a state
    // that waiting here could make true.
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

// SLOW(>=2s): stores 160 complete comments, opens the real page at the 120th one's address under
// a throttled CPU, samples every frame while 24 keys move the focus, and reads each frame's place.
test("a row an address or a key places on screen stays at its place while the rows around it are drawn @phone", async ({
  browser,
}, testInfo) => {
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
  const context = await asUser(browser, "alice");
  try {
    const { page, phone } = await throttledPage(context, testInfo);
    // Sample every frame from the load on, from the layout that frame paints, as the fill's row
    // above does: in the callback of a ResizeObserver on the root made afresh in each
    // animation-frame callback (`watch`), which the browser calls after every observer the page
    // made before it, the tree's keeper's among them (`IssueTree.tsx`'s `keepTheReadersRow`), so
    // the sample reads the row where that keeper's correction leaves it, as the frame paints it.
    // Each sample reads the row that holds the focus and its box, the named row's box and every
    // row on screen. A layout-shift observer keeps every shift the browser reports, with what it
    // moved. A key counts from its keydown on, heard on the window before any listener of the
    // page's.
    await page.addInitScript(
      ({ namedId }: { namedId: string }) => {
        if (window !== window.top) return;
        const place: PlaceRecord = { done: false, frames: [], longFrames: [], shifts: [] };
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
        if (PerformanceObserver.supportedEntryTypes.includes("long-animation-frame")) {
          new PerformanceObserver((list) => {
            for (const entry of list.getEntries()) {
              const frame = entry as PerformanceEntry & LongFrame;
              place.longFrames.push({
                blockingDuration: frame.blockingDuration,
                duration: frame.duration,
                renderStart: frame.renderStart,
                scripts: frame.scripts.map((script) => ({
                  duration: script.duration,
                  executionStart: script.executionStart,
                  forcedStyleAndLayoutDuration: script.forcedStyleAndLayoutDuration,
                  invoker: script.invoker,
                  invokerType: script.invokerType,
                  sourceCharPosition: script.sourceCharPosition,
                  sourceFunctionName: script.sourceFunctionName,
                  sourceURL: script.sourceURL,
                  startTime: script.startTime,
                })),
                startTime: frame.startTime,
                styleAndLayoutStart: frame.styleAndLayoutStart,
              });
            }
          }).observe({ buffered: true, type: "long-animation-frame" });
        }
        let presses = 0;
        window.addEventListener(
          "keydown",
          () => {
            presses += 1;
          },
          { capture: true }
        );
        const read = (sample: ResizeObserver): void => {
          sample.disconnect();
          const row = document.activeElement?.closest("[data-issue-body] [data-node-row]") ?? null;
          const box = row?.getBoundingClientRect();
          const drawn = new Map<string, Element>();
          for (const element of document.querySelectorAll("[data-issue-body] [data-node-row]")) {
            const id = element.getAttribute("data-node-id");
            if (id !== null) drawn.set(id, element);
          }
          const namedBox = drawn.get(namedId)?.getBoundingClientRect();
          // The rows on screen, read until the first key: the keys move rows on purpose.
          const visible: { id: string; top: number }[] = [];
          for (const [id, element] of drawn) {
            if (presses > 0) break;
            const { bottom, top } = element.getBoundingClientRect();
            if (bottom > 0 && top < innerHeight) visible.push({ id, top });
          }
          place.frames.push({
            body: (row?.querySelector("[data-node-body]") ?? null) !== null,
            box: box === undefined ? null : { bottom: box.bottom, top: box.top },
            focused: row?.getAttribute("data-node-id") ?? null,
            named: namedBox === undefined ? null : { bottom: namedBox.bottom, top: namedBox.top },
            presses,
            rows: drawn.size,
            scrollY,
            time: performance.now(),
            visible,
          });
          if (!place.done && place.frames.length < 20_000) requestAnimationFrame(watch);
        };
        // This script runs before the page's own parse, where the document may hold no root
        // element yet, and observing none throws: the root is read in each frame, and a frame
        // without one waits for the next.
        function watch(): void {
          const root: Element | null = document.documentElement;
          if (root === null) {
            requestAnimationFrame(watch);
            return;
          }
          const sample = new ResizeObserver(() => read(sample));
          sample.observe(root);
        }
        requestAnimationFrame(watch);
      },
      { namedId: named.id }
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
    // these 160 long rows, inside the frames this row samples.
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
    // Every key's observation frames have passed; stop and read the recorded run once, so the
    // checks retain every sampled failure instead of waiting for a later position to pass.
    const place = await page.evaluate(() => {
      const sampled = window.__outlinePlace;
      if (sampled === undefined) return null;
      sampled.done = true;
      return sampled;
    });
    if (place === null) throw new Error("the page ran no sampler");
    await testInfo.attach("outline-place-frames", {
      body: JSON.stringify(place, null, 2),
      contentType: "application/json",
    });
    expect(place.frames.length, "the sampler recorded no frame").toBeGreaterThan(0);

    // The landing, in every frame from the first that draws any row, whether or not the named row
    // holds the focus yet: the named row is drawn, on screen, at the place the landing leaves it,
    // its top in the landing's last frame (R43: the row the address names is in the viewport at
    // the first drawing of the rows).
    const { inView, landedTop, landing, shift, viewport } = landingOf(place, phone);
    expect(landedTop, "no frame of the landing drew the named row").toBeDefined();
    expect(
      landing.filter(({ named: box }) => {
        // This predicate reads a recorded frame, not the live page; waiting cannot change its box.
        return box === null || !inView(box) || Math.abs(box.top - (landedTop ?? 0)) > STILL;
      }),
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
    await context.close();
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

/** The page a native outline row reads, and whether it is the phone's. */
interface ThrottledPage {
  readonly page: Page;
  readonly phone: boolean;
}

/** Opens a page of the new issue page for `context` at the project's size, under its CPU rate:
 *  1440 by 900 px at 2 times slower on the desktop, 390 by 844 px at 4 times on the phone. */
async function throttledPage(context: BrowserContext, testInfo: TestInfo): Promise<ThrottledPage> {
  await withIssuePage(context, "alice");
  const page = await context.newPage();
  const phone = testInfo.project.name === "iphone";
  await page.setViewportSize(phone ? PHONE : DESKTOP);
  const session = await context.newCDPSession(page);
  await session.send("Emulation.setCPUThrottlingRate", { rate: phone ? 4 : 2 });
  return { page, phone };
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

/** What the landing's checks read of a run: the viewport's height, the frames of the landing -
 *  every frame before the first key that drew any row - the named row's top in the last of them,
 *  whether a box stands on screen, and the run's cumulative layout shift. */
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
