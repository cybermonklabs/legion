/** @stack real its claim is which path of the built web app leaves a cached keyboard reopen of an
 *  Inbox thread without its native Element Timing mark, as the page's own `dispatch.inbox.open`
 *  mark names it in `missed_paint`, which only a two-process stack serves */
/*
 * A diagnostic, not a row of the browser lane: it runs only where `INBOX_OPEN_FORCED=on`, in
 * two-process mode, against a built web app. Each row seeds alice's Inbox with two unanchored
 * document comment threads (a root and one reply each) and one long issue comment thread, and,
 * at 1024 x 768, `FORCED_ITERATIONS` times in a fresh context: opens thread A with a click, goes
 * back to the list, opens thread B with a click, and returns to A with `j`, A's read cached. One
 * forced sequence acts on that last open alone. Each row writes `<sequence>.json` under its output
 * directory, with every mark of the reopen and the entries a passive observer saw, and prints one
 * summary line that counts the paths the marks' `missed_paint` records name.
 *
 * Each forced sequence acts when the reopen's painter attaches the first holder it built, tagged,
 * in A's root body, and expects the outcome the end rule gives: the open ends at an element's paint
 * made after the element's latest insertion, and an element in view at completion with no such
 * paint makes it a missing observation, which ends at an estimate.
 * `scroll-clipped-at-delivery` scrolls the pane past its content after that holder's first paint
 * and before Chromium delivers it, and back 300 ms later: the paint came in view, so it ends the
 * open.
 * `replace-after-paint` replaces that holder, after its first paint, with a copy holding its words:
 * the copy is a later insertion that paints itself, so the open ends at the copy's paint.
 * `tagged-after-paint` takes the identifier off that holder for the frame that first paints it, so
 * Chromium makes no entry for it: a missing observation, never an early end.
 * `unloaded-picture-after-paint` does the same, so the watch saves a frame estimate of a result it
 * finds drawn and waits a second for that holder's entry; inside that second, at least
 * `PLANT_AFTER_MS` and `PLANT_AFTER_FRAMES` frames after the paint, it puts beside the holder a
 * picture tagged with the open's identifier, whose address the driver never answers. A result
 * still drawing at the open's bound ends over the bound, never at the estimate the watch saved,
 * which stands only for a completed result whose paint went unobserved.
 * `target-scrolled-out` scrolls the pane, before the frame that first paints that holder, just far
 * enough that it leaves the pane for good while the root's later words stay shown: out of view at
 * completion, it is not waited for, and the open ends at the paints in view.
 * `watcher-armed-late` needs a build that delays the result watch's arming by
 * `window.__INBOX_OPEN_ARM_DELAY_MS` and counts each delayed arming in
 * `window.__INBOX_OPEN_ARM_DELAYED`: the watch reads insertions and entries from the press, so the
 * open still ends at its paint. The product has no such hook, so that row runs only where
 * `INBOX_OPEN_FORCED_ARM_DELAY=on` as well.
 * The picture sequences reopen a root whose picture, which the driver answers with one pixel,
 * stands above its opening words; the B sequences reopen one of two paragraphs, holder A and the
 * later holder B. Each of them presses the middle of the column, off its scrollbar, before it
 * moves anything (`letTheColumnGo`), and its record notes that press as the driver's, with its
 * time from the reopen's press (`column-pressed`).
 * `visible-image-offscreen-text` stands the picture 600 x 1200 px at the pane's top, the root's
 * words below the fold: the loaded picture's paint in view ends the open, and the words out of
 * view are not waited for.
 * `visible-image-scroll-back` stands the picture so too, then scrolls the pane past its content
 * after the picture's first paint and before Chromium delivers it, and back 300 ms later: that
 * paint came in view, so it ends the open.
 * Each B sequence stands A out of view and what follows B below it, so B is the one holder of
 * the result in view once the sequence brings it in.
 * `visible-b-after-scroll` puts B below the pane, where Chromium paints it out of view, and
 * scrolls it in 250 ms later with no input the page hears: Chromium makes no later entry for B,
 * so the open is a missing observation, and a scroll the page did not write is the reader's, so
 * its record names that scroll and its time.
 * `visible-b-after-resize` hides A and puts B 100 px below the pane, where Chromium paints it out
 * of view, and 200 ms later the driver makes the window 300 px taller, which brings B into view
 * with no scroll: a missing observation whose record names the reader's resize and its time, and
 * no scroll, the reader's or an ambiguous one. It writes no scroll, since a scroll the page did
 * not write would be the reader's.
 * `visible-b-after-anchoring` reopens a root that parts A from B with a gap and follows B with
 * room, and holds the thread's reply unread, so the page's opening scroll brings that reply into
 * view below the root and leaves B painted out of view above the pane. It keeps the root out of
 * the browser's choice of an anchor and holds the open with a stand-in for content still to draw.
 * Once the press has let the column go, it inserts a block below B, above the view, which the
 * browser's scroll anchoring scrolls past, then removes that block and the room down to a
 * paragraph in view, which anchoring scrolls back past, bringing B into view, and takes the
 * stand-in away: a missing observation whose record names no reader's scroll and no ambiguous
 * one, since a scroll the browser makes because of the page is the page's. It writes no scroll,
 * and records every write of the column's scroll by a script.
 * `visible-b-after-fade` puts B in the pane at opacity 0 and fades it in 250 ms later: Chromium
 * times no paint made at opacity 0, and times B's first paint once the fade has made it visible,
 * so the open ends at that paint.
 * `no-target-b-after-scroll` takes the identifier off B, removes the root's tagged holders 120 ms
 * later and scrolls B in at 250 ms: a body in view with no element that carries the open's
 * identifier makes the open a missing observation.
 *
 * It asserts the harness's sanity, that every estimate mark of a supported browser carries a
 * `missed_paint` record and no native mark carries one, and each sequence's outcome on every
 * iteration, a native mark for the `none` control; for a picture or B sequence, also that its
 * force stood where it says and what its missed-paint record names, and for the unloaded picture,
 * that it went in before the mark and stood in view, unloaded, at it (`forcedProblems`).
 */

import { writeFileSync } from "node:fs";
import type { DatadogRum } from "@datadog/browser-rum-slim";
import type { Page } from "@playwright/test";

import {
  INBOX_OPEN_LATER_ATTRIBUTE,
  inboxOpenInView,
  inboxOpenPrefix,
} from "../web/src/lib/inbox-open-end";
import { PRESS_LIMIT_MS } from "../web/src/lib/timing-contract";
import { setLiveSessions } from "./agents";
import {
  createArtifactComment,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  listMyReplies,
} from "./api";
import { LAYOUTS } from "./inbox-open-press-record";
import { readerMarks, restoreReaderMarks } from "./inbox-open-press-seed";
import {
  asSession,
  holdReadMarks,
  replyRowId,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { tenAtATime } from "./scale-seed";
import { expect, test } from "./test";
import { signIn } from "./users";

const enabled = process.env.INBOX_OPEN_FORCED === "on";
const armDelay = process.env.INBOX_OPEN_FORCED_ARM_DELAY === "on";
const iterations = Number(process.env.FORCED_ITERATIONS || "10");
if (!Number.isInteger(iterations) || iterations < 1) {
  throw new Error(`FORCED_ITERATIONS ${iterations} is not a whole number of iterations`);
}

/** Each forced sequence, and how its reopen ends: as the end rule gives it, or over the open's
 *  bound for a result still drawing there. */
const SEQUENCES = {
  none: "native",
  "scroll-clipped-at-delivery": "native",
  "watcher-armed-late": "native",
  "replace-after-paint": "native",
  "tagged-after-paint": "estimate",
  "unloaded-picture-after-paint": "overBound",
  "target-scrolled-out": "native",
  "visible-image-offscreen-text": "native",
  "visible-image-scroll-back": "native",
  "visible-b-after-scroll": "estimate",
  "visible-b-after-resize": "estimate",
  "visible-b-after-anchoring": "estimate",
  "visible-b-after-fade": "native",
  "no-target-b-after-scroll": "estimate",
} as const;
type Sequence = keyof typeof SEQUENCES;
/** What a picture or B sequence moves: the picture its root holds above its opening words, or B,
 *  the later of its root's two paragraphs (`rootBody`). */
const MOVED: Partial<Record<Sequence, "b" | "picture">> = {
  "no-target-b-after-scroll": "b",
  "visible-b-after-anchoring": "b",
  "visible-b-after-fade": "b",
  "visible-b-after-resize": "b",
  "visible-b-after-scroll": "b",
  "visible-image-offscreen-text": "picture",
  "visible-image-scroll-back": "picture",
};
/** Where the picture sequences' picture is, which the driver answers itself. */
const PICTURE_URL = "https://forced-picture.test/loop.png";
/** Where the unloaded picture sequence's picture is, which the driver never answers. */
const NEVER_PICTURE_URL = "https://forced-picture.test/never.png";
/** How long, and how many frames, after the holder's first paint the unloaded picture sequence
 *  puts its picture in: after the watch's frame estimate, which two frames of a drawn result take,
 *  and well inside the second the watch then waits for a native entry. */
const PLANT_AFTER_MS = 300;
const PLANT_AFTER_FRAMES = 5;
/** The words that open B. */
const B_MARKER = "Paragraph B is the later holder.";
/** The words that open each paragraph of the room below B in the anchoring sequence's root. */
const ROOM_MARKER = "Room paragraph";

const PROJECT = "FORCED";
const ARM_DELAY_MS = 200;
/** How long the page must have sent no read before a press. */
const QUIET_MS = 1_500;
/** How long past the press limit the driver waits for the page's own mark. */
const MARK_GRACE_MS = 3_000;
/** How long the driver keeps reading entries after a mark that was not an element's paint. */
const AFTER_ESTIMATE_MS = 3_000;
/** How long after the resize sequence has placed B the driver makes the window taller, and by how
 *  much. */
const RESIZE_AFTER_MS = 200;
const RESIZE_PX = 300;

/** One Element Timing entry as a passive observer saw it: whether Chromium painted it in view (a
 *  non-empty intersection), when the paint was made (`paintTime`, null where the browser gives
 *  none) and when its frame was presented (`renderTime`), which can come after a task the page ran
 *  after that paint, and whether its element is the picture or B a sequence moved. */
interface SeenEntry {
  readonly arrival: number;
  readonly connected: boolean | null;
  readonly identifier: string;
  readonly inView: boolean;
  readonly paintTime: number | null;
  readonly renderTime: number;
  readonly role: "b" | "picture" | null;
}

interface SeenMark {
  readonly at: number;
  readonly context: Record<string, unknown>;
  readonly item: string | null;
}

/** What the driver did to the reopen, and when. */
interface Note {
  readonly at: number;
  readonly event: string;
  readonly [field: string]: unknown;
}

/** Where one moved holder stands: whether the end rule's own test reads it in view
 *  (`inboxOpenInView`), its opacity, whether it carries the open's identifier and, for the
 *  picture, whether it has loaded. */
interface Place {
  readonly loaded?: boolean;
  readonly opacity: string;
  readonly shown: boolean;
  readonly tagged: boolean;
}

/** Where a picture or B sequence's holders stand: A, B and the picture, each null where the root
 *  holds none or it has left the page, and the pane's scroll. */
interface Places {
  readonly a: Place | null;
  readonly b: Place | null;
  readonly picture: Place | null;
  readonly scrollTop: number;
}

/** What the page's first script keeps (`instrument`). */
interface ForcedState {
  armed: boolean;
  /** Whether the forced sequence acted on the reopen. */
  fired: boolean;
  /** The reopened thread's result, a selector for its tagged elements in any selection
   *  generation, and words of its root's body. */
  target: string | null;
  tagged: string;
  marker: string;
  /** The reopened thread's tagged elements already on the page when the reopen was armed. */
  staleTags: WeakSet<Element>;
  /** Each write of the reading column's scroll by a script in the anchoring sequence: an
   *  assignment of its offset, a scroll call on it, a `scrollIntoView` of an element in it, or a
   *  focus that may scroll it. */
  readonly columnWrites: { at: number; how: string }[];
  lastRequest: number;
  /** The picture or B, once a picture or B sequence has found it. */
  moving: Element | null;
  /** Where the moved holders stand now, once a picture or B sequence has moved them, and where
   *  they stood at the reopen's mark. */
  places: (() => Places) | null;
  atMark: Places | null;
  readonly entries: SeenEntry[];
  readonly inputs: { at: number; type: string; key: string | null }[];
  readonly marks: SeenMark[];
  readonly notes: Note[];
}

declare global {
  interface Window {
    __inboxForced: ForcedState;
    __INBOX_OPEN_ARM_DELAY_MS?: number;
    __INBOX_OPEN_ARM_DELAYED?: number;
    DD_RUM?: DatadogRum;
  }
}

/** The page's first script: the marks, the inputs, the entries a passive observer sees, and the
 *  one forced sequence of this row. It reads the end rule's in-view test from its source text, so
 *  where it says a moved holder stands is where the result watch reads it. */
function instrument({
  bMarker,
  inViewSource,
  laterAttribute,
  moved,
  neverPicture,
  roomMarker,
  sequence,
}: {
  bMarker: string;
  inViewSource: string;
  laterAttribute: string;
  moved: "b" | "picture" | null;
  /** Where the unloaded picture sequence's picture is, and how long and how many frames after the
   *  holder's first paint it goes in. */
  neverPicture: { readonly url: string; readonly afterMs: number; readonly afterFrames: number };
  roomMarker: string;
  sequence: Sequence;
}): void {
  const inView = new Function(`return (${inViewSource});`)() as (element: Element) => boolean;
  const state: ForcedState = {
    armed: false,
    atMark: null,
    columnWrites: [],
    entries: [],
    fired: false,
    inputs: [],
    lastRequest: performance.now(),
    marker: "",
    marks: [],
    moving: null,
    notes: [],
    places: null,
    staleTags: new WeakSet(),
    tagged: "",
    target: null,
  };
  window.__inboxForced = state;
  const note = (event: string, values: Record<string, unknown> = {}) => {
    state.notes.push({ at: performance.now(), event, ...values });
  };
  const delivered = (identifier: string | null) =>
    state.entries.some((entry) => entry.identifier === identifier);

  for (const type of ["pointerdown", "keydown"]) {
    addEventListener(
      type,
      (event) => {
        if (!event.isTrusted) return;
        state.inputs.push({
          at: event.timeStamp,
          key: event instanceof KeyboardEvent ? event.key : null,
          type,
        });
      },
      { capture: true }
    );
  }
  if (sequence === "visible-b-after-anchoring") {
    // Wrapped before the page's own script runs, so the record tells a scroll of the column that
    // a script wrote from one the browser made by itself.
    const column = "[data-inbox-pane-scroller]";
    const wrote = (how: string) => state.columnWrites.push({ at: performance.now(), how });
    const offset = Object.getOwnPropertyDescriptor(Element.prototype, "scrollTop");
    const setOffset = offset?.set;
    if (offset !== undefined && setOffset !== undefined) {
      Object.defineProperty(Element.prototype, "scrollTop", {
        ...offset,
        set(this: Element, value: number) {
          if (this.matches(column)) wrote("scrollTop");
          setOffset.call(this, value);
        },
      });
    }
    for (const name of ["scroll", "scrollBy", "scrollTo"] as const) {
      const call = Element.prototype[name];
      Element.prototype[name] = function (this: Element, ...args: unknown[]) {
        if (this.matches(column)) wrote(name);
        Reflect.apply(call, this, args);
      };
    }
    const intoView = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = function (this: Element, ...args: unknown[]) {
      if (this.closest(column) !== null) wrote("scrollIntoView");
      Reflect.apply(intoView, this, args);
    };
    const focus = HTMLElement.prototype.focus;
    HTMLElement.prototype.focus = function (this: HTMLElement, options?: FocusOptions) {
      if (options?.preventScroll !== true && this.closest(column) !== null) wrote("focus");
      focus.call(this, options);
    };
  }
  new PerformanceObserver((list) => {
    if (list.getEntries().some((entry) => entry.name.includes("/api/"))) {
      state.lastRequest = performance.now();
    }
  }).observe({ buffered: true, type: "resource" });
  new PerformanceObserver((list) => {
    const arrival = performance.now();
    for (const entry of list.getEntries() as (PerformanceEntry & {
      element: Element | null;
      identifier: string;
      paintTime?: number;
      renderTime: number;
      intersectionRect: DOMRectReadOnly;
    })[]) {
      state.entries.push({
        arrival,
        connected: entry.element === null ? null : entry.element.isConnected,
        identifier: entry.identifier,
        inView: entry.intersectionRect.width > 0 && entry.intersectionRect.height > 0,
        paintTime: typeof entry.paintTime === "number" ? entry.paintTime : null,
        renderTime: entry.renderTime,
        role: entry.element !== null && entry.element === state.moving ? moved : null,
      });
    }
  }).observe({ buffered: true, type: "element" });

  // The RUM SDK sets `window.DD_RUM` once it loads; its `addAction` is the call every mark of the
  // page makes (`rumMark`, `lib/rum.ts`), as the press driver reads it.
  let api: Window["DD_RUM"];
  Object.defineProperty(window, "DD_RUM", {
    configurable: true,
    get: () => api,
    set: (value: NonNullable<Window["DD_RUM"]>) => {
      const addAction = value.addAction.bind(value);
      value.addAction = (name, context) => {
        if (name === "dispatch.inbox.open") {
          const copied: Record<string, unknown> = JSON.parse(JSON.stringify(context ?? {}));
          if (state.armed && state.atMark === null && state.places !== null) {
            state.atMark = state.places();
          }
          state.marks.push({
            at: performance.now(),
            context: copied,
            item: new URL(location.href).searchParams.get("item"),
          });
          // An entry that Chromium holds until the page draws again arrives after this frame.
          if (state.armed && copied.render_source !== "element") {
            const frame = document.createElement("div");
            frame.style.cssText =
              "position:fixed;left:0;top:0;width:2px;height:2px;background:#000;z-index:2147483647";
            document.body.append(frame);
            note("frame-outside-result");
          }
        }
        addAction(name, context);
      };
      api = value;
    },
  });

  // The column keeps the reopened thread's first unread reply where the opening scroll put it
  // while what stands above that reply draws (`keepTheirTurn`, `PaneDocument.tsx`), so it would
  // put back what a picture or B sequence moves. A press in the column lets it go, as the reader's
  // does; the open's own record takes a press for the reader's scroll only on a scrollbar, and
  // this one lands in the middle of the column.
  const letTheColumnGo = (scroller: HTMLElement) => {
    const box = scroller.getBoundingClientRect();
    const x = scroller.clientLeft + scroller.clientWidth / 2;
    const y = scroller.clientTop + scroller.clientHeight / 2;
    for (const type of ["pointerdown", "pointerup"]) {
      scroller.dispatchEvent(
        new PointerEvent(type, { bubbles: true, clientX: box.left + x, clientY: box.top + y })
      );
    }
    const press = state.inputs.at(-1);
    note("column-pressed", {
      by: "driver",
      fromPressMs: press === undefined ? null : performance.now() - press.at,
      onScrollbar:
        x >= scroller.clientLeft + scroller.clientWidth ||
        y >= scroller.clientTop + scroller.clientHeight,
      trusted: false,
    });
  };
  /** The holders a picture or B sequence moves in the reopened root's body: A, the paragraph that
   *  holds the root's opening words, and the picture or B; undefined until all are attached. */
  const holdersOf = (body: HTMLElement) => {
    const paragraphs = [...body.querySelectorAll<HTMLElement>(`p${state.tagged}`)];
    const a = paragraphs.find((holder) => holder.textContent?.includes(state.marker) === true);
    const b =
      moved === "b"
        ? paragraphs.find((holder) => holder.textContent?.includes(bMarker) === true)
        : undefined;
    const picture = moved === "picture" ? body.querySelector("img") : null;
    if (a === undefined || (moved === "b" ? b === undefined : picture === null)) return undefined;
    return { a, b: b ?? null, picture };
  };
  /** Where A, B and the picture stand in the pane now. */
  const placesOf =
    (a: Element, picture: HTMLImageElement | null, scroller: HTMLElement) => (): Places => {
      const place = (element: Element | null): Place | null =>
        element === null || !element.isConnected
          ? null
          : {
              opacity: getComputedStyle(element).opacity,
              shown: inView(element),
              tagged: element.matches(state.tagged),
            };
      // A note records where the picture stands at the instant it is taken; each later note
      // takes its own, so no answer here decides what the sequence does next.
      const drawn = place(picture);
      return {
        a: place(a),
        b: moved === "b" ? place(state.moving) : null,
        picture:
          picture === null || drawn === null
            ? null
            : { ...drawn, loaded: picture.complete && picture.naturalWidth > 0 },
        scrollTop: scroller.scrollTop,
      };
    };
  const forcePicture = (a: HTMLElement, picture: HTMLImageElement, scroller: HTMLElement) => {
    // Taller than the pane, at its top, the picture leaves the root's words below the fold.
    picture.style.cssText = "display:block;width:600px;height:1200px;max-height:none";
    scroller.scrollTop = 0;
    const places = placesOf(a, picture, scroller);
    state.moving = picture;
    state.places = places;
    note("picture-prepared", { places: places() });
    if (sequence !== "visible-image-scroll-back") return;
    // The frame after the picture has loaded paints it first; a task its callback posts runs
    // after that paint and before Chromium reports it.
    const clip = () =>
      requestAnimationFrame(() =>
        setTimeout(() => {
          const before = scroller.scrollTop;
          scroller.style.paddingBottom = "200vh";
          scroller.scrollTop = scroller.scrollHeight;
          note("clipped", {
            delivered: state.entries.some((entry) => entry.role === "picture"),
            places: places(),
          });
          setTimeout(() => {
            scroller.style.paddingBottom = "";
            scroller.scrollTop = before;
            note("unclipped", {
              delivered: state.entries.some((entry) => entry.role === "picture"),
              places: places(),
            });
          }, 300);
        }, 0)
      );
    if (picture.complete) clip();
    else picture.addEventListener("load", clip, { once: true });
  };
  /** Puts beside `holder`, `afterFrames` frames and at least `afterMs` after its first paint, a
   *  picture tagged with the open's identifier that never loads. */
  const plantUnloadedPicture = (
    holder: HTMLElement,
    identifier: string,
    scroller: HTMLElement | null
  ) => {
    const painted = performance.now();
    const plant = () => {
      if (!holder.isConnected || scroller === null) {
        note(scroller === null ? "no-scroller" : "no-target");
        return;
      }
      const picture = document.createElement("img");
      picture.alt = "";
      // Sized, so that its box stands in view while it loads, which is where the watch reads a
      // picture still loading.
      picture.style.cssText = "display:block;width:240px;height:160px";
      picture.setAttribute("elementtiming", `${identifier}-unloaded`);
      picture.src = neverPicture.url;
      holder.after(picture);
      const places = placesOf(holder, picture, scroller);
      state.places = places;
      const press = state.inputs.at(-1);
      note("picture-planted", {
        fromPressMs: press === undefined ? null : performance.now() - press.at,
        places: places(),
      });
    };
    const afterFrames = (left: number) => {
      if (left > 0) requestAnimationFrame(() => afterFrames(left - 1));
      else setTimeout(plant, Math.max(0, painted + neverPicture.afterMs - performance.now()));
    };
    afterFrames(neverPicture.afterFrames);
  };
  const forceLater = (body: HTMLElement, a: HTMLElement, b: HTMLElement, scroller: HTMLElement) => {
    const fade = sequence === "visible-b-after-fade";
    const untagged = sequence === "no-target-b-after-scroll";
    state.moving = b;
    const places = placesOf(a, null, scroller);
    state.places = places;
    // No scroll anchoring of the browser's own moves the pane when the force moves A and B.
    scroller.style.overflowAnchor = "none";
    // B's margins stay inside the body, so the body stands in the pane with A gone as with A there.
    body.style.display = "flow-root";
    // What follows B stays below the pane wherever the pane stands at B, and leaves the column room
    // to scroll that far.
    b.style.marginBottom = "1500px";
    if (sequence === "visible-b-after-resize") {
      // Hidden, A shows nothing, and the force writes no scroll: any scroll of the column the page
      // did not write is the reader's.
      a.style.visibility = "hidden";
      const below = () =>
        b.getBoundingClientRect().top -
        (scroller.getBoundingClientRect().top + scroller.clientTop + scroller.clientHeight);
      // B's top 100 px below the pane, inside the area Chromium paints around a scroller's view.
      // Twice, since B's margin collapses with A's and moves B by its own size only past it.
      for (let pass = 0; pass < 2; pass += 1) {
        b.style.marginTop = `${Number.parseFloat(getComputedStyle(b).marginTop) + 100 - below()}px`;
      }
      addEventListener(
        "resize",
        () => note("b-shown", { height: scroller.clientHeight, places: places() }),
        { once: true }
      );
      note("b-prepared", { height: scroller.clientHeight, places: places() });
      return;
    }
    // Room below, kept, so no scroll is clamped back. A box is never shorter than its own padding,
    // so this makes the column 300vh tall, its foot below the window's: the resize sequence, whose
    // column must end at the window's foot to grow with it, writes no scroll and so needs no room.
    scroller.style.paddingBottom = "300vh";
    if (fade) {
      // B starts transparent with no transition, so it paints nothing before it fades in.
      const style = document.createElement("style");
      style.textContent =
        "[data-forced-fade]{opacity:0}[data-forced-fade][data-forced-shown]{opacity:1;transition:opacity 150ms linear}";
      document.head.append(style);
      b.setAttribute("data-forced-fade", "");
      // The document's capture listener runs before the watch's own on the page's root.
      const faded = (event: Event) => {
        if (event.target !== b || !("propertyName" in event) || event.propertyName !== "opacity") {
          return;
        }
        document.removeEventListener("transitionend", faded, true);
        note("b-faded", { places: places() });
      };
      document.addEventListener("transitionend", faded, true);
    }
    if (untagged) b.removeAttribute("elementtiming");
    // B lies in the pane for the fade, else below it, inside the area Chromium paints around a
    // scroller's view, so Chromium paints it out of view.
    b.style.marginTop = fade ? "300px" : "1500px";
    // The pane's top sits 100 px below A: the body is shown, and A is not.
    scroller.scrollTop +=
      a.getBoundingClientRect().bottom - scroller.getBoundingClientRect().top + 100;
    note("b-prepared", { places: places() });
    if (untagged) {
      setTimeout(() => {
        const tags = body.querySelectorAll(state.tagged);
        for (const tag of tags) tag.remove();
        note("target-removed", {
          places: places(),
          removed: tags.length,
          tagged: body.querySelectorAll(state.tagged).length,
        });
      }, 120);
    }
    setTimeout(() => {
      const scrollBefore = scroller.scrollTop;
      if (fade) b.setAttribute("data-forced-shown", "");
      else {
        scroller.scrollTop +=
          b.getBoundingClientRect().top - scroller.getBoundingClientRect().top - 200;
      }
      note("b-shown", { places: places(), scrollBefore });
      if (!fade) return;
      // A frame callback reads the opacity its frame paints with, so the first that reads more
      // than 0 comes before any paint of B made with B visible.
      const visible = () => {
        const { opacity } = getComputedStyle(b);
        if (opacity === "0") requestAnimationFrame(visible);
        else note("b-visible", { opacity });
      };
      requestAnimationFrame(visible);
    }, 250);
  };
  const forceAnchoring = (
    body: HTMLElement,
    a: HTMLElement,
    b: HTMLElement,
    scroller: HTMLElement
  ) => {
    state.moving = b;
    const places = placesOf(a, null, scroller);
    state.places = places;
    const turn = b.closest<HTMLElement>("[data-inbox-thread-turn]");
    if (turn === null) {
      note("no-turn");
      return;
    }
    // The root's turn, at the level where the reply follows it, left out of the browser's choice
    // of an anchor: the anchor is then the reply, which the page's opening scroll left in view
    // below the root's room, so whatever goes into or out of the root above it moves the column.
    let root: HTMLElement = turn;
    while (
      root.nextElementSibling === null &&
      root.parentElement !== null &&
      !root.parentElement.matches("[data-inbox-thread]")
    ) {
      root = root.parentElement;
    }
    root.style.overflowAnchor = "none";
    const box = scroller.getBoundingClientRect();
    const top = box.top + scroller.clientTop;
    // While it is in view the open is not complete; fixed, it moves nothing, and the browser never
    // takes it for an anchor.
    const later = document.createElement("div");
    later.setAttribute(laterAttribute, "");
    later.style.cssText = `position:fixed;left:${box.left + scroller.clientLeft + 8}px;top:${top + 8}px;width:8px;height:8px;overflow-anchor:none;pointer-events:none`;
    body.append(later);
    // A frame callback runs before its frame's paint, and a task it posts runs after that paint.
    const afterPaint = (step: () => void) => requestAnimationFrame(() => setTimeout(step, 0));
    afterPaint(() => {
      note("b-prepared", { places: places() });
      letTheColumnGo(scroller);
      afterPaint(() => {
        const inserted = document.createElement("div");
        inserted.style.height = "300px";
        const scrollBefore = scroller.scrollTop;
        // How far down the column's content the paragraph after B stands: the block, with no
        // margin of its own, also parts the margins B and that paragraph shared, so it pushes
        // what follows it down by more than its own height.
        const next = b.nextElementSibling;
        const down = () =>
          next === null ? Number.NaN : next.getBoundingClientRect().top + scroller.scrollTop;
        const from = down();
        b.after(inserted);
        note("inserted", {
          height: inserted.offsetHeight,
          overflowAnchor: getComputedStyle(scroller).overflowAnchor,
          pushed: down() - from,
          scrollBefore,
        });
        afterPaint(() => {
          note("anchored", { places: places() });
          // The room from B down to its first paragraph that stands far enough into the pane that
          // B, which comes down to that paragraph, shows whole.
          const rooms = [...body.querySelectorAll("p")].filter(
            (paragraph) => paragraph.textContent?.includes(roomMarker) === true
          );
          const reach = b.getBoundingClientRect().height + 40;
          const kept = rooms.findIndex(
            (paragraph) => paragraph.getBoundingClientRect().top - top >= reach
          );
          const taken = kept === -1 ? rooms : rooms.slice(0, kept);
          const scrollBefore = scroller.scrollTop;
          const bTop = b.getBoundingClientRect().top - top;
          inserted.remove();
          for (const paragraph of taken) paragraph.remove();
          note("removed", { bTop, rooms: rooms.length, scrollBefore, taken: taken.length });
          afterPaint(() => {
            note("b-shown", { bTop: b.getBoundingClientRect().top - top, places: places() });
            later.remove();
            note("released");
          });
        });
      });
    });
  };
  const acts = sequence !== "none" && sequence !== "watcher-armed-late";
  // A mutation callback runs in a microtask of the task that changed the page, before the frame
  // that first paints what the change attached.
  new MutationObserver(() => {
    if (!state.armed || state.fired || state.target === null || !acts) return;
    // The first holder the reopen built, tagged, in A's root body. The root's own words pick the
    // body, since the pane can keep an element of a thread shown before, and a tag already on the
    // page when the reopen was armed is an earlier selection's.
    const tagged = [...document.querySelectorAll(state.target)]
      .flatMap((result) => [
        ...result.querySelectorAll<HTMLElement>(`[data-inbox-open-body] ${state.tagged}`),
      ])
      .find(
        (holder) =>
          !state.staleTags.has(holder) &&
          holder.closest("[data-inbox-open-body]")?.textContent?.includes(state.marker) === true
      );
    const body = tagged?.closest<HTMLElement>("[data-inbox-open-body]");
    if (tagged === undefined || !body) return;
    const holders = moved === null ? null : holdersOf(body);
    if (holders === undefined) return;
    state.fired = true;
    const identifier = tagged.getAttribute("elementtiming") ?? "";
    note("built", {
      identifier,
      pending:
        body.closest("[data-markdown-pending]") !== null ||
        body.querySelector("[data-markdown-pending]") !== null,
    });
    const scroller = body.closest<HTMLElement>("[data-inbox-pane-scroller]");
    if (holders !== null) {
      if (scroller === null) {
        note("no-scroller");
        return;
      }
      // The anchoring sequence lets the column go only once the page has kept the reply.
      if (sequence !== "visible-b-after-anchoring") letTheColumnGo(scroller);
      if (holders.picture !== null) forcePicture(holders.a, holders.picture, scroller);
      else if (holders.b === null) return;
      else if (sequence === "visible-b-after-anchoring") {
        forceAnchoring(body, holders.a, holders.b, scroller);
      } else forceLater(body, holders.a, holders.b, scroller);
      return;
    }
    if (sequence === "target-scrolled-out") {
      if (scroller === null) {
        note("no-scroller");
        return;
      }
      // Room below, kept, so the scroll is not clamped back; the move is the holder's slice in
      // the pane and one pixel more, so the root's later lines stay in it.
      scroller.style.paddingBottom = "200vh";
      const top = scroller.getBoundingClientRect().top;
      const move = Math.max(0, Math.ceil(tagged.getBoundingClientRect().bottom - top) + 1);
      scroller.scrollTop += move;
      note("scrolled-out", {
        bodyShown: body.getBoundingClientRect().bottom > top,
        identifier,
        move,
        targetBottom: tagged.getBoundingClientRect().bottom - top,
      });
    } else if (sequence === "tagged-after-paint" || sequence === "unloaded-picture-after-paint") {
      // Asked for after this round of mutation callbacks, the frame callback runs after any the
      // page's watch asked for in it and before the frame's paint; a task it posts runs after the
      // paint.
      queueMicrotask(() =>
        requestAnimationFrame(() => {
          tagged.removeAttribute("elementtiming");
          note("untagged", { delivered: delivered(identifier), identifier });
          setTimeout(() => {
            tagged.setAttribute("elementtiming", identifier);
            note("tagged", {
              connected: tagged.isConnected,
              delivered: delivered(identifier),
              identifier,
            });
            if (sequence === "unloaded-picture-after-paint") {
              plantUnloadedPicture(tagged, identifier, scroller);
            }
          }, 0);
        })
      );
    } else {
      // The frame after the attachment paints the holder first; a task its callback posts runs
      // after that paint and before Chromium reports it.
      requestAnimationFrame(() => {
        setTimeout(() => {
          if (!tagged.isConnected) {
            note("no-target");
            return;
          }
          if (sequence === "replace-after-paint") {
            const fresh = tagged.cloneNode(false) as HTMLElement;
            fresh.append(...tagged.childNodes);
            tagged.replaceWith(fresh);
            note("replaced", { delivered: delivered(identifier), identifier });
            return;
          }
          if (scroller === null) {
            note("no-scroller");
            return;
          }
          const before = scroller.scrollTop;
          scroller.style.paddingBottom = "200vh";
          scroller.scrollTop = scroller.scrollHeight;
          note("clipped", {
            before,
            delivered: delivered(identifier),
            identifier,
            scrollTop: scroller.scrollTop,
          });
          setTimeout(() => {
            scroller.style.paddingBottom = "";
            scroller.scrollTop = before;
            note("unclipped", { delivered: delivered(identifier), scrollTop: scroller.scrollTop });
          }, 300);
        }, 0);
      });
    }
  }).observe(document, {
    attributeFilter: ["data-markdown-pending"],
    attributes: true,
    childList: true,
    subtree: true,
  });
}

interface ForcedSeed {
  readonly document: string;
  readonly long: string;
  /** Each unanchored thread's root, with the first sentence of the root's body. */
  readonly threads: readonly { readonly id: string; readonly opening: string }[];
}

/** The Markdown of an unanchored thread's root: for a picture sequence, the picture above its
 *  opening words; for a B sequence, holder A and the later holder B, which the anchoring sequence
 *  parts with a gap and follows with room, so the root overflows the pane and its first unread
 *  reply opens scrolled into view below them; else the words and list every other sequence
 *  reopens. */
function rootBody(sequence: Sequence, opening: string): string {
  const moved = MOVED[sequence];
  if (moved === "picture") return [`![Loop picture](${PICTURE_URL})`, "", opening].join("\n");
  const a = `${opening} ${"Holder A keeps its words. ".repeat(6)}`;
  const b = `${B_MARKER} ${"Holder B keeps its words. ".repeat(6)}`;
  if (sequence === "visible-b-after-anchoring") {
    return [
      a,
      ...Array.from({ length: 12 }, (_, index) => `Gap paragraph ${index + 1} keeps A above B.`),
      b,
      ...Array.from(
        { length: 30 },
        (_, index) => `${ROOM_MARKER} ${index + 1} stands between B and the reply.`
      ),
    ].join("\n\n");
  }
  if (moved === "b") return [a, "", b].join("\n");
  return [
    opening,
    "",
    "A cached body keeps its completed Markdown, so a reopen draws it at once. ".repeat(8),
    "",
    "- The root keeps its words.",
    "- The reply keeps its own.",
    "",
    "The note closes with one sentence.",
  ].join("\n");
}

/** Alice's Inbox: a long issue comment thread, then two unanchored comment threads on a project
 *  document, each her root (`rootBody`) and the session's reply. */
async function seedInbox(sequence: Sequence): Promise<ForcedSeed> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: PROJECT, name: "Forced cached reopen" });
  const issue = await createIssue({ project: PROJECT, title: "A long comment thread" });
  const long = await seedCommentThread(issue.key, "The long thread's root.", "Long reply 1.");
  await tenAtATime(83, (index) =>
    createComment(
      issue.key,
      {
        body: `Long reply ${index + 2}. ${"A paragraph the long thread holds below the fold. ".repeat(12)}`,
        reply_to: long,
      },
      asSession()
    )
  );
  const document = await createProjectDocument(PROJECT, {
    content: [
      "# Reopen runbook",
      "",
      "## Steps",
      "",
      "The threads on this document have no anchor.",
    ].join("\n"),
    name: "forced-reopen.md",
  });
  const threads: { id: string; opening: string }[] = [];
  for (const number of [1, 2]) {
    const opening = `Runbook note ${number} opens with one sentence.`;
    const root = await createArtifactComment(document.artifact.id, {
      body: rootBody(sequence, opening),
    });
    await createArtifactComment(
      document.artifact.id,
      { body: `Runbook note reply ${number}.`, reply_to: root.id },
      asSession()
    );
    threads.push({ id: root.id, opening });
  }
  await expect
    .poll(
      async () => {
        const rows = (await listMyReplies({ kind: ["reply"], state: "inbox" })).rows ?? [];
        return [...threads.map(({ id }) => id), long].every((id) =>
          rows.some((row) => row.thread_id === id)
        );
      },
      { message: "alice's Inbox lists the three threads", timeout: 60_000 }
    )
    .toBe(true);
  return { document: document.artifact.id, long, threads };
}

/** Waits until the page has finished every read for `QUIET_MS`. */
async function quiet(page: Page): Promise<void> {
  await page.waitForFunction(
    (quietMs: number) => performance.now() - window.__inboxForced.lastRequest > quietMs,
    QUIET_MS,
    { polling: 250, timeout: 60_000 }
  );
}

/** The first mark from `from` on of an open of `item` that started at or after the last input,
 *  or null once the press limit and its grace have passed without one. */
async function markOf(page: Page, from: number, item: string): Promise<SeenMark | null> {
  return page
    .waitForFunction(
      ({ from, item }) => {
        const { inputs, marks } = window.__inboxForced;
        const last = inputs.at(-1);
        if (last === undefined) return null;
        return (
          marks.slice(from).find((mark) => {
            const pressToMark = mark.context.press_to_mark_ms;
            return (
              mark.item === item &&
              typeof pressToMark === "number" &&
              mark.at - pressToMark >= last.at - 2
            );
          }) ?? null
        );
      },
      { from, item },
      { polling: 50, timeout: PRESS_LIMIT_MS + MARK_GRACE_MS }
    )
    .then((handle) => handle.jsonValue() as Promise<SeenMark>)
    .catch((error: unknown) => {
      if (error instanceof Error && error.name === "TimeoutError") return null;
      throw error;
    });
}

/** How a mark ended: Chromium's paint of an element, an estimate, past the bound, or no mark. */
function outcomeOf(mark: SeenMark | null): "native" | "estimate" | "overBound" | "noMark" {
  if (mark === null) return "noMark";
  if (typeof mark.context.over_bound_ms === "number") return "overBound";
  return mark.context.render_source === "element" ? "native" : "estimate";
}

/** The paths a mark's missed-paint record names: the completion check its last pass stopped at,
 *  the check of each of the open's own entries, the hold its lower bound ends at and whether that
 *  hold kept its part of the view from being shown, the reader's scroll, the reader's resize, and
 *  a scroll of the column the watch could not tell from the browser's anchoring, with its limit. */
function pathsOf(mark: SeenMark | null): string[] {
  const missed = mark?.context.missed_paint;
  if (typeof missed !== "object" || missed === null) return [];
  const record = missed as {
    ambiguous_scroll?: { limit?: unknown };
    incomplete?: unknown;
    checks?: Record<string, unknown>;
    lower_bound?: { hold?: unknown; kept_view?: unknown };
    reader_resize?: unknown;
    reader_scroll?: unknown;
  };
  return [
    `incomplete:${String(record.incomplete)}`,
    ...Object.keys(record.checks ?? {}).map((check) => `entry:${check}`),
    ...(record.lower_bound === undefined
      ? []
      : [
          `lower-bound:${String(record.lower_bound.hold)} ${record.lower_bound.kept_view === true ? "kept view" : "delayed mark"}`,
        ]),
    ...(record.reader_scroll === undefined ? [] : ["reader-scroll"]),
    ...(record.reader_resize === undefined ? [] : ["reader-resize"]),
    ...(record.ambiguous_scroll === undefined
      ? []
      : [`ambiguous-scroll:${String(record.ambiguous_scroll.limit)}`]),
  ];
}

/** What one reopen of a picture or B sequence, or of the unloaded picture, shows beyond its
 *  outcome, each miss one problem: its press on the column and its force standing where the
 *  sequence says, by the force's notes and where the moved holders stood at the mark; Chromium's
 *  paints of the picture or of B; the column's scroll writes and the driver's inputs where the
 *  sequence must make none; and what the missed-paint record names. */
function forcedProblems(
  sequence: Sequence,
  seen: {
    readonly atMark: Places | null;
    readonly columnWrites: readonly { readonly at: number }[];
    readonly entries: readonly SeenEntry[];
    readonly inputs: readonly { readonly at: number; readonly key: string | null }[];
    readonly notes: readonly Note[];
  },
  mark: SeenMark | null
): string[] {
  if (sequence === "unloaded-picture-after-paint") return unloadedPictureProblems(seen, mark);
  const moved = MOVED[sequence];
  if (moved === undefined) return [];
  const problems: string[] = [];
  const noted = (event: string) => seen.notes.find((note) => note.event === event);
  const placed = (event: string) => noted(event)?.places as Places | undefined;
  const { atMark } = seen;
  if (noted("column-pressed")?.onScrollbar !== false) {
    problems.push("did not note its press in the column, off the scrollbar");
  }
  if (moved === "picture") {
    const prepared = placed("picture-prepared");
    if (prepared?.picture?.shown !== true || prepared.a?.shown !== false) {
      problems.push("did not stand the picture in view with the root's words below the fold");
    }
    if (
      atMark?.picture?.shown !== true ||
      atMark.picture.loaded !== true ||
      atMark.a?.shown !== false
    ) {
      problems.push("had no loaded picture in view, or the root's words in view, at the mark");
    }
    if (!seen.entries.some((entry) => entry.role === "picture" && entry.inView)) {
      problems.push("got no paint of the picture made in view");
    }
    const clipped = noted("clipped");
    if (sequence === "visible-image-scroll-back") {
      if (
        clipped === undefined ||
        mark === null ||
        clipped.at >= mark.at ||
        placed("clipped")?.picture?.shown !== false ||
        placed("unclipped")?.picture?.shown !== true
      ) {
        problems.push("did not scroll the picture out of the pane and back while the open waited");
      }
      if (clipped?.delivered !== false) {
        problems.push("had the picture's paint delivered before it scrolled the picture out");
      }
      // The paint's own time, as the end rule reads it: the frame that painted the picture can be
      // presented after the task that scrolled it out, so its `renderTime` follows the scroll.
      if (
        clipped === undefined ||
        !seen.entries.some(
          (entry) =>
            entry.role === "picture" &&
            entry.inView &&
            (entry.paintTime ?? entry.renderTime) < clipped.at
        )
      ) {
        problems.push(
          "got no paint of the picture made in view before it scrolled the picture out"
        );
      }
    }
    return problems;
  }
  const paths = pathsOf(mark);
  const prepared = placed("b-prepared");
  const shown = placed("b-shown");
  const paintsOfB = seen.entries.filter((entry) => entry.role === "b");
  const press = seen.inputs.find((input) => input.key === "j")?.at;
  const pressToMark = mark?.context.press_to_mark_ms;
  const missed = mark?.context.missed_paint as
    | { readonly [field: string]: { readonly at_ms?: unknown } | undefined }
    | undefined;
  /** Whether the missed-paint record names `field` at a time from the press no earlier than
   *  `from` and no later than the mark. */
  const timed = (field: "reader_resize" | "reader_scroll", from: number | undefined) => {
    const at = missed?.[field]?.at_ms;
    return (
      typeof at === "number" &&
      typeof pressToMark === "number" &&
      press !== undefined &&
      from !== undefined &&
      at >= from - press - 1 &&
      at <= pressToMark
    );
  };
  if (prepared?.a?.shown !== false || prepared.b?.shown !== false) {
    problems.push("did not start with A and B out of view");
  }
  if (atMark?.b?.shown !== true || atMark.a?.shown === true) {
    problems.push("did not have B, and not A, in view at the mark");
  }
  if (sequence === "visible-b-after-scroll") {
    if (!timed("reader_scroll", noted("b-shown")?.at)) {
      problems.push("did not name the reader's scroll at the time it brought B in");
    }
  } else if (paths.includes("reader-scroll")) {
    problems.push("named a reader's scroll");
  }
  const preparedAt = noted("b-prepared")?.at;
  if (sequence === "visible-b-after-resize") {
    if (
      !timed("reader_resize", preparedAt === undefined ? undefined : preparedAt + RESIZE_AFTER_MS)
    ) {
      problems.push("did not name the reader's resize at its time");
    }
  } else if (paths.includes("reader-resize")) {
    problems.push("named a reader's resize");
  }
  if (
    (sequence === "visible-b-after-resize" || sequence === "visible-b-after-anchoring") &&
    paths.some((path) => path.startsWith("ambiguous-scroll:"))
  ) {
    problems.push("named a scroll of the column it could not tell from the browser's anchoring");
  }
  if (sequence === "visible-b-after-fade") {
    const faded = placed("b-faded");
    if (
      prepared?.b?.opacity !== "0" ||
      faded?.b?.shown !== true ||
      faded.b.opacity !== "1" ||
      faded.scrollTop !== prepared.scrollTop
    ) {
      problems.push("did not fade B in where it stood");
    }
    const began = noted("b-shown")?.at ?? Number.POSITIVE_INFINITY;
    const visible = noted("b-visible")?.at ?? Number.POSITIVE_INFINITY;
    if (paintsOfB.some((entry) => entry.renderTime <= began)) {
      problems.push("got a paint of B made before the fade began");
    }
    if (paintsOfB.some((entry) => entry.renderTime > began && entry.renderTime < visible)) {
      problems.push("got a paint of B made while the fade still held B at opacity 0");
    }
    const duration = mark?.context.duration_ms;
    const end = press === undefined || typeof duration !== "number" ? Number.NaN : press + duration;
    if (
      !paintsOfB.some(
        (entry) =>
          entry.inView && entry.renderTime >= visible && Math.abs(entry.renderTime - end) <= 1
      )
    ) {
      problems.push("did not end at a paint of B made in view once the fade had made B visible");
    }
    return problems;
  }
  if (sequence === "visible-b-after-resize") {
    if (
      shown?.b?.shown !== true ||
      shown.scrollTop !== prepared?.scrollTop ||
      !(Number(noted("b-shown")?.height) > Number(noted("b-prepared")?.height))
    ) {
      problems.push("did not bring B into view by a taller pane, with no scroll");
    }
  } else if (sequence === "visible-b-after-anchoring") {
    const pressed = noted("column-pressed");
    const inserted = noted("inserted");
    const removed = noted("removed");
    const shownAt = noted("b-shown")?.at;
    if (!(Number(prepared?.scrollTop) > 0)) {
      problems.push("did not stand the column below its top, by the page's opening scroll");
    }
    if (inserted?.overflowAnchor === "none") {
      problems.push("found the column's scroll anchoring off, so the browser made no scroll");
    }
    if (
      !(Number(inserted?.pushed) >= Number(inserted?.height)) ||
      !(
        Math.abs(
          Number(placed("anchored")?.scrollTop) -
            Number(inserted?.scrollBefore) -
            Number(inserted?.pushed)
        ) <= 1
      )
    ) {
      problems.push(
        "did not see anchoring scroll the column down by as far as the block put above the view pushed what follows it"
      );
    }
    const scrolledUp = Number(removed?.scrollBefore) - Number(shown?.scrollTop);
    if (
      shown?.b?.shown !== true ||
      !(scrolledUp > Number(inserted?.height)) ||
      !(Math.abs(scrolledUp - (Number(noted("b-shown")?.bTop) - Number(removed?.bTop))) <= 1)
    ) {
      problems.push("did not see anchoring scroll the column up by what left above the view, B in");
    }
    if (
      pressed === undefined ||
      shownAt === undefined ||
      seen.columnWrites.some((write) => write.at >= pressed.at && write.at <= shownAt)
    ) {
      problems.push("saw a script write the column's scroll between the press on it and B in view");
    }
    if (seen.inputs.some((input) => input.key !== "j")) {
      problems.push("got an input other than the driver's j");
    }
  } else if (shown?.b?.shown !== true || shown.scrollTop === noted("b-shown")?.scrollBefore) {
    problems.push("did not scroll B into view");
  }
  if (sequence === "no-target-b-after-scroll") {
    const removed = noted("target-removed");
    if (
      prepared?.b?.tagged !== false ||
      removed === undefined ||
      removed.removed === 0 ||
      removed.tagged !== 0
    ) {
      problems.push("did not leave the root with no tagged holder");
    }
    if (!paths.includes("incomplete:body_without_target")) {
      problems.push("did not stop at a body in view with no target");
    }
    return problems;
  }
  if (paintsOfB.length === 0 || paintsOfB.some((entry) => entry.inView)) {
    problems.push("got no paint of B, or one made in view");
  }
  if (
    !paths.includes("incomplete:target_unpainted") ||
    !(paths.includes("entry:not_visible") || paths.includes("entry:clipped_earlier"))
  ) {
    problems.push("did not name a paint made out of view");
  }
  return problems;
}

/** What one reopen of the unloaded picture sequence shows beyond its outcome: the picture went in
 *  before the mark, in view, and still stood there unloaded at it, so the result was still drawing
 *  at the open's bound. */
function unloadedPictureProblems(
  seen: { readonly atMark: Places | null; readonly notes: readonly Note[] },
  mark: SeenMark | null
): string[] {
  const problems: string[] = [];
  const planted = seen.notes.find((note) => note.event === "picture-planted");
  if (planted === undefined) return ["did not put the unloaded picture in"];
  if ((planted.places as Places | undefined)?.picture?.shown !== true) {
    problems.push("did not put the unloaded picture in view");
  }
  if (mark !== null && planted.at >= mark.at) {
    problems.push("put the unloaded picture in only after the mark");
  }
  if (seen.atMark?.picture?.shown !== true || seen.atMark.picture.loaded !== false) {
    problems.push("had no unloaded picture in view at the mark");
  }
  return problems;
}

/** Makes the window `RESIZE_PX` taller `RESIZE_AFTER_MS` after the resize sequence has placed B,
 *  as a reader's resize of the window does; nothing where it never placed B. */
async function resizeAfterB(page: Page, notes: number): Promise<void> {
  const placed = await page
    .waitForFunction(
      (from) => window.__inboxForced.notes.slice(from).some((note) => note.event === "b-prepared"),
      notes,
      { polling: 20, timeout: PRESS_LIMIT_MS }
    )
    .then(
      () => true,
      (error: unknown) => {
        if (error instanceof Error && error.name === "TimeoutError") return false;
        throw error;
      }
    );
  if (!placed) return;
  // B must paint below the pane before the window grows, so Chromium's only entry for it is out
  // of view when the resize brings it in; RESIZE_AFTER_MS spans several frames for that paint.
  await page.waitForTimeout(RESIZE_AFTER_MS);
  await page.setViewportSize({
    height: LAYOUTS.intermediate.height + RESIZE_PX,
    width: LAYOUTS.intermediate.width,
  });
}

for (const sequence of Object.keys(SEQUENCES) as Sequence[]) {
  const expected = SEQUENCES[sequence];
  // SLOW(>=2s): each iteration loads a fresh context, opens three threads and, after an estimate, reads entries for three more seconds.
  test(`a cached keyboard reopen of an unanchored document comment thread under ${sequence}`, async ({
    browser,
  }, testInfo) => {
    test.skip(!enabled, "only a command that sets INBOX_OPEN_FORCED=on runs this");
    test.skip(
      sequence === "watcher-armed-late" && !armDelay,
      "only a build with the arm-delay overlay and INBOX_OPEN_FORCED_ARM_DELAY=on runs this"
    );
    test.setTimeout(120_000 + iterations * (3 * (PRESS_LIMIT_MS + MARK_GRACE_MS) + 40_000));
    const seed = await seedInbox(sequence);
    const marks = await readerMarks();
    const records: Record<string, unknown>[] = [];
    const problems: string[] = [];
    const outcomes = { estimate: 0, native: 0, noMark: 0, overBound: 0 };
    const paths: Record<string, number> = {};
    try {
      for (let iteration = 1; iteration <= iterations; iteration += 1) {
        await restoreReaderMarks(marks);
        const context = await browser.newContext({ viewport: LAYOUTS.intermediate });
        try {
          if (MOVED[sequence] === "picture") {
            await context.route(PICTURE_URL, (route) =>
              route.fulfill({
                body: Buffer.from(ONE_PIXEL_PNG, "base64"),
                contentType: "image/png",
              })
            );
          }
          if (sequence === "unloaded-picture-after-paint") {
            // Never answered, so the picture is still loading at the open's bound.
            await context.route(NEVER_PICTURE_URL, () => new Promise<void>(() => {}));
          }
          await signIn(context, "alice");
          await context.addInitScript(instrument, {
            bMarker: B_MARKER,
            inViewSource: inboxOpenInView.toString(),
            laterAttribute: INBOX_OPEN_LATER_ATTRIBUTE,
            moved: MOVED[sequence] ?? null,
            neverPicture: {
              afterFrames: PLANT_AFTER_FRAMES,
              afterMs: PLANT_AFTER_MS,
              url: NEVER_PICTURE_URL,
            },
            roomMarker: ROOM_MARKER,
            sequence,
          });
          const page = await context.newPage();
          if (sequence === "visible-b-after-anchoring") await holdReadMarks(page);
          await page.goto("/?assignee=everyone");
          await page.locator("[data-inbox-row]").first().waitFor({ timeout: 60_000 });
          await page.waitForFunction(() => window.DD_RUM !== undefined, undefined, {
            timeout: 30_000,
          });
          await quiet(page);
          const order = await page
            .locator("[data-inbox-row]")
            .evaluateAll((listed) => listed.map((row) => row.getAttribute("data-inbox-row") ?? ""));
          // `j` from B's reading view opens the row below B.
          const [b, a] = seed.threads
            .map((thread) => ({ ...thread, at: order.indexOf(replyRowId(thread.id)) }))
            .sort((first, second) => first.at - second.at);
          if (a === undefined || b === undefined || b.at === -1 || a.at !== b.at + 1) {
            throw new Error(`j from B must reach A, and the list holds ${order.join(", ")}`);
          }
          const rowA = replyRowId(a.id);
          const rowB = replyRowId(b.id);
          const drawnA = `#inbox-pane [data-inbox-thread="${a.id}"]`;
          const drawnB = `#inbox-pane [data-inbox-thread="${b.id}"]`;

          await page.locator(`[data-inbox-row="${rowA}"]`).locator("time").first().click();
          await page.locator(drawnA).waitFor({ timeout: 60_000 });
          const firstOpen = await markOf(page, 0, rowA);
          await page.keyboard.press("Escape");
          await page.waitForFunction(
            () => new URL(location.href).searchParams.get("item") === null
          );
          await quiet(page);
          const beforeB = await page.evaluate(() => window.__inboxForced.marks.length);
          await page.locator(`[data-inbox-row="${rowB}"]`).locator("time").first().click();
          await page.locator(drawnB).waitFor({ timeout: 60_000 });
          const openB = await markOf(page, beforeB, rowB);
          await quiet(page);

          // The driver cannot know the selection generation the press will mint, so it matches
          // the identifier's parts on either side of a stand-in generation.
          const [head, tail] = inboxOpenPrefix("\n", a.id).split("\n");
          const start = await page.evaluate(
            ({ armDelayMs, marker, sequence, tagged, target }) => {
              const state = window.__inboxForced;
              state.target = target;
              state.tagged = tagged;
              state.marker = marker;
              state.staleTags = new WeakSet(document.querySelectorAll(tagged));
              state.fired = sequence === "watcher-armed-late";
              if (state.fired) window.__INBOX_OPEN_ARM_DELAY_MS = armDelayMs;
              state.armed = true;
              return {
                at: performance.now(),
                columnWrites: state.columnWrites.length,
                delayed: window.__INBOX_OPEN_ARM_DELAYED ?? 0,
                entries: state.entries.length,
                inputs: state.inputs.length,
                marks: state.marks.length,
                notes: state.notes.length,
              };
            },
            {
              armDelayMs: ARM_DELAY_MS,
              marker: a.opening,
              sequence,
              tagged: `[elementtiming^="${head}"][elementtiming*="${tail}"]`,
              target: drawnA,
            }
          );
          await page.keyboard.press("j");
          if (sequence === "visible-b-after-resize") await resizeAfterB(page, start.notes);
          const mark = await markOf(page, start.marks, rowA);
          const outcome = outcomeOf(mark);
          if (outcome === "estimate" || outcome === "overBound") {
            // Long enough for an entry the browser still delivers after the mark to be recorded.
            await page.waitForTimeout(AFTER_ESTIMATE_MS);
          }
          // Read once after the mark and its wait: every list here only grows, so a later read
          // could add entries but would not change which inputs, marks or sequence this row saw.
          const seen = await page.evaluate((from) => {
            const state = window.__inboxForced;
            return {
              columnWrites: state.columnWrites.slice(from.columnWrites),
              delayed: (window.__INBOX_OPEN_ARM_DELAYED ?? 0) - from.delayed,
              entries: state.entries.slice(from.entries),
              fired: state.fired,
              inputs: state.inputs.slice(from.inputs),
              item: new URL(location.href).searchParams.get("item"),
              marks: state.marks.slice(from.marks),
              notes: state.notes.slice(from.notes),
              now: performance.now(),
              atMark: state.atMark,
            };
          }, start);
          const missedPaint = mark?.context.missed_paint;
          records.push({
            a: rowA,
            b: rowB,
            columnPress: seen.notes.find((note) => note.event === "column-pressed") ?? null,
            firstOpen,
            iteration,
            mark,
            missedPaint: missedPaint ?? null,
            openB,
            outcome,
            start,
            ...seen,
          });
          outcomes[outcome] += 1;
          for (const path of pathsOf(mark)) paths[path] = (paths[path] ?? 0) + 1;
          if (seen.item !== rowA) problems.push(`iteration ${iteration} landed on ${seen.item}`);
          if (seen.inputs.at(-1)?.key !== "j") {
            problems.push(`iteration ${iteration}'s last input was not j`);
          }
          if (sequence !== "none" && !seen.fired) {
            problems.push(`iteration ${iteration} did not apply ${sequence}`);
          }
          if (sequence === "watcher-armed-late" && seen.delayed === 0) {
            problems.push(`iteration ${iteration} armed on time: the build lacks the arm delay`);
          }
          for (const problem of forcedProblems(sequence, seen, mark)) {
            problems.push(`iteration ${iteration} ${problem}`);
          }
          if (
            outcome === "estimate" &&
            mark?.context.element_timing === "supported" &&
            missedPaint === undefined
          ) {
            problems.push(`iteration ${iteration}'s estimate names no missed paint`);
          }
          if (outcome !== "estimate" && missedPaint !== undefined) {
            problems.push(`iteration ${iteration}'s ${outcome} mark names a missed paint`);
          }
          if (outcome !== expected) {
            problems.push(
              `iteration ${iteration} ended ${outcome}, where the end rule gives ${expected}`
            );
          }
        } finally {
          await context.close();
        }
      }
    } finally {
      const summary = { ...outcomes, paths, problems };
      const path = testInfo.outputPath(`${sequence}.json`);
      writeFileSync(
        path,
        JSON.stringify(
          {
            chromium: browser.version(),
            iterations,
            records,
            seed,
            sequence,
            summary,
            viewport: LAYOUTS.intermediate,
          },
          null,
          1
        )
      );
      await testInfo.attach(sequence, { contentType: "application/json", path });
      console.log(
        `inbox-open-forced ${sequence}: native ${outcomes.native}, estimate ${outcomes.estimate}, over bound ${outcomes.overBound}, no mark ${outcomes.noMark}, paths ${JSON.stringify(paths)}`
      );
    }
    expect(
      problems,
      `${sequence}: harness sanity, the missed-paint records and the outcome the end rule gives`
    ).toEqual([]);
  });
}
