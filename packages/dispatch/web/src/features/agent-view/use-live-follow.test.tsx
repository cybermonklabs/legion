import { expect, jest, spyOn, test } from "bun:test";
import { act, render } from "@testing-library/react";
import { type ReactNode, useCallback, useRef, useState } from "react";

import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { thePageLeftItThere } from "../doc/readers-place";
import type { LivePlace } from "./live-views";
import { HELD_LAYOUT_ATTRIBUTE, TURN_PART_ATTRIBUTE } from "./readers-line";
import {
  atLiveEnd,
  LIVE_SCROLL_FLOOR,
  type LiveFollowControl,
  restoreKeyboardLiveEnd,
  useLiveFollow,
} from "./use-live-follow";

// happy-dom has no layout engine, no ResizeObserver and no hit testing, so the harness is the
// geometry: the viewport starts `VIEWPORT_HEIGHT` tall and `VIEWPORT_WIDTH` wide with its top
// edge at `VIEWPORT_TOP`, every turn is `TURN_HEIGHT` tall, and `extraHeight` models growth or
// shrinkage of the content.
// The viewport's rounded scroll metrics include the CSS reservation; the wrapper's box does not.
const TURN_HEIGHT = 100;
const TURN_SELECTOR = "[data-message-id]";
const VIEWPORT_HEIGHT = 300;
const VIEWPORT_TESTID = "live-viewport";
const VIEWPORT_TOP = 50;
const VIEWPORT_WIDTH = 100;

interface Geometry {
  /** Height above every turn that changes with no change to the DOM, as a picture loading in a
   *  row there does: it moves every turn down. */
  aboveHeight: number;
  /** The fractional fixtures model the browser's limit at the last whole device pixel. */
  deviceScale?: number;
  /** Content beyond the rendered turns: the text a turn is streaming, or a fold collapsing when
   *  negative. */
  extraHeight: number;
  /** Height a turn has beyond `TURN_HEIGHT`, by its id, as a part in it formatted taller than its
   *  held text. */
  grown?: Readonly<Record<string, number>>;
  /** What the element stores, before a read clamps it. */
  scrollTop: number;
  viewportHeight: number;
  /** The viewport's width inside it (`clientWidth`). The harness lays out no text, so a row that
   *  draws the thread at another width also sets the heights its parts rewrap to. */
  viewportWidth: number;
}

interface Props {
  contentIds: string[];
  /** Whether the view is the one in front, as the shell tells it. */
  front: boolean;
  /** Where the store says this session's reader was, which a waking view starts at. */
  initialPlace: LivePlace | null;
  /** Every place the hook has reported, newest last. */
  places: (LivePlace | null)[];
  ownSendCount: number;
  replayCount: number;
  /** The turns the DOM actually holds, where they lag the ids the way assistant-ui's runtime
   *  does; `null` renders `contentIds` itself. */
  renderedIds: string[] | null;
  /** Whether the first Dispatch read still has not answered. */
  storedPending: boolean;
  /** Changing it remounts the viewport element, as the view's error boundary does when a reset
   *  replaces the node under the mounted hook. */
  viewportKey: string;
}

function box(top: number, height: number): DOMRect {
  return {
    bottom: top + height,
    height,
    left: 0,
    right: 100,
    toJSON: () => ({}),
    top,
    width: 100,
    x: 0,
    y: top,
  };
}

/** A turn's parts, where a row gives it some: each child carrying the height it is drawn at in
 *  `data-height`, as a reasoning part and the answer under it are. */
function partsOf(turn: Element): Element[] {
  return [...turn.children].filter((child) => child.hasAttribute("data-height"));
}

function heightOf(part: Element): number {
  return Number(part.getAttribute("data-height"));
}

/** Each turn the viewport draws, with its top under the transcript's `aboveHeight` and its
 *  height: its parts' heights where it has parts, else `TURN_HEIGHT` and what it has `grown`. */
function turnBoxes(
  viewport: HTMLElement,
  geometry: Geometry
): { height: number; top: number; turn: Element }[] {
  let top = 0;
  return [...viewport.querySelectorAll(TURN_SELECTOR)].map((turn) => {
    const parts = partsOf(turn);
    const height =
      parts.length > 0
        ? parts.reduce((sum, part) => sum + heightOf(part), 0)
        : TURN_HEIGHT + (geometry.grown?.[turn.getAttribute("data-message-id") ?? ""] ?? 0);
    const box = { height, top, turn };
    top += height;
    return box;
  });
}

function transcriptHeight(node: HTMLElement, geometry: Geometry): number {
  const turns = turnBoxes(node, geometry).reduce((sum, turn) => sum + turn.height, 0);
  return Math.max(0, turns + geometry.aboveHeight + geometry.extraHeight);
}

function installGeometry(node: HTMLElement, geometry: Geometry): void {
  // Every element starts at the top of its content, so a node that replaces another carries
  // none of its position - which is the whole difficulty a replaced viewport makes.
  geometry.scrollTop = 0;
  const floor = () => {
    const spacer = node.querySelector<HTMLElement>("[data-floor-spacer]");
    return Number.parseFloat(spacer?.style.getPropertyValue(LIVE_SCROLL_FLOOR) ?? "") || 0;
  };
  const clamp = (top: number) => {
    let end = transcriptHeight(node, geometry) - geometry.viewportHeight;
    const scale = geometry.deviceScale;
    if (scale !== undefined) {
      // Chromium reports the device-pixel limit as a single-precision CSS-pixel offset.
      end = Math.fround(Math.floor(end * scale) / scale);
    }
    return Math.max(0, Math.min(top, Math.max(end, floor())));
  };
  Object.defineProperty(node, "clientHeight", {
    configurable: true,
    get: () => Math.round(geometry.viewportHeight),
  });
  Object.defineProperty(node, "clientWidth", {
    configurable: true,
    get: () => Math.round(geometry.viewportWidth),
  });
  Object.defineProperty(node, "scrollHeight", {
    configurable: true,
    get: () =>
      Math.round(Math.max(transcriptHeight(node, geometry), geometry.viewportHeight + floor())),
  });
  Object.defineProperty(node, "scrollTop", {
    configurable: true,
    get: () => clamp(geometry.scrollTop),
    set: (value: number) => {
      geometry.scrollTop = clamp(value);
    },
  });
}

function installRects(geometry: Geometry): () => void {
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const viewport = this.closest<HTMLElement>(`[data-testid="${VIEWPORT_TESTID}"]`);
    if (viewport === null) {
      return box(0, 0);
    }
    if (viewport === this) {
      return box(VIEWPORT_TOP, geometry.viewportHeight);
    }
    if (viewport.firstElementChild === this) {
      return box(VIEWPORT_TOP - viewport.scrollTop, transcriptHeight(viewport, geometry));
    }
    const turns = turnBoxes(viewport, geometry);
    const turn = turns.find((drawn) => drawn.turn === this);
    if (turn !== undefined) {
      return box(VIEWPORT_TOP + geometry.aboveHeight + turn.top - viewport.scrollTop, turn.height);
    }
    const holder = turns.find((drawn) => drawn.turn === this.parentElement);
    if (holder === undefined || !this.hasAttribute("data-height")) return box(0, 0);
    const parts = partsOf(holder.turn);
    const above = parts
      .slice(0, parts.indexOf(this))
      .reduce((sum, part) => sum + heightOf(part), 0);
    return box(
      VIEWPORT_TOP + geometry.aboveHeight + holder.top + above - viewport.scrollTop,
      heightOf(this)
    );
  });
  return () => spy.mockRestore();
}

/** The hit test the hook probes the reader's turn with, over the same geometry `installRects`
 *  draws: happy-dom answers every point with null, which would leave the hook its "nothing can
 *  be hit-tested" fallback and no row about where the reader actually is. */
function installHitTest(geometry: Geometry): () => void {
  const spy = spyOn(document, "elementFromPoint").mockImplementation((_x: number, y: number) => {
    const viewport = document.querySelector<HTMLElement>(`[data-testid="${VIEWPORT_TESTID}"]`);
    if (viewport === null || y < VIEWPORT_TOP || y > VIEWPORT_TOP + geometry.viewportHeight) {
      return null;
    }
    const offset = y - VIEWPORT_TOP - geometry.aboveHeight + viewport.scrollTop;
    const hit = turnBoxes(viewport, geometry).find(
      (drawn) => offset >= drawn.top && offset < drawn.top + drawn.height
    );
    if (hit === undefined) return null;
    // A turn the browser skips the contents of as it comes on screen is hit as its own box.
    if (hit.turn.hasAttribute("data-skipped")) return hit.turn;
    let partTop = hit.top;
    for (const part of partsOf(hit.turn)) {
      if (offset < partTop + heightOf(part)) return part;
      partTop += heightOf(part);
    }
    return hit.turn;
  });
  return () => spy.mockRestore();
}

function Harness({
  contentIds,
  control,
  front,
  geometry,
  initialPlace,
  ownSendCount,
  places,
  renderedIds,
  replayCount,
  storedPending,
  viewportKey,
}: Props & {
  control: { current: LiveFollowControl | null };
  geometry: Geometry;
}): ReactNode {
  // The element itself, held the way `AgentThread` holds it: a callback ref into state, so a
  // replaced node reaches the hook.
  const [viewport, setViewport] = useState<HTMLDivElement | null>(null);
  const spacer = useRef<HTMLDivElement>(null);
  // The geometry must be on the element before the hook's own layout effects read it, and React
  // attaches a child's ref before the parent's effects run.
  const attach = useCallback(
    (node: HTMLDivElement | null) => {
      if (node !== null) {
        installGeometry(node, geometry);
      }
      setViewport(node);
    },
    [geometry]
  );
  control.current = useLiveFollow({
    contentIds,
    front,
    initialPlace,
    onPlace: useCallback(
      (place: LivePlace | null) => {
        places.push(place);
      },
      [places]
    ),
    ownSendCount,
    replayCount,
    spacer,
    storedPending,
    viewport,
  });
  return (
    <div data-testid={VIEWPORT_TESTID} key={viewportKey} ref={attach}>
      {/* The content wrapper, whose height is the transcript's: the hook observes it too. */}
      <div>
        {(renderedIds ?? contentIds).map((id) => (
          <div data-message-id={id} key={id} />
        ))}
      </div>
      <div data-floor-spacer="" ref={spacer} />
    </div>
  );
}

interface LiveFollowHarness {
  /** Whether the hook reports the viewport following the live end. */
  readonly atEnd: () => boolean;
  readonly count: () => number;
  /** A hold on the reader's line, as a part that comes near the reader takes one, or a turn that
   *  swaps from its held form (`kind`). */
  readonly holdLine: (kind?: "swap") => () => void;
  readonly jumpToEnd: () => void;
  /** A layout change, with the browser's clamp applied but no scroll event dispatched yet. */
  readonly layout: (change: Partial<Geometry>) => void;
  /** Whether the hook reports the reader placed, which the live view's near watch waits for
   *  (`AgentThread.tsx`). */
  readonly placed: () => boolean;
  /** The reader's position, as the element reports it. */
  readonly position: () => number;
  /** Every place the hook has reported to the store, newest last. */
  readonly reported: () => readonly (LivePlace | null)[];
  /** A content or viewport resize the browser reports to the hook's observer. */
  readonly resize: (target?: Element) => void;
  /** One scroll event on the viewport the hook holds now, after whatever it changed about the
   *  geometry. */
  readonly scroll: (change?: Partial<Geometry>) => void;
  readonly stop: () => void;
  /** A render with changed props, as the view's own data would make. */
  readonly update: (next: Partial<Props>) => void;
  /** The commit that brings a rebuild's turns to the DOM, and the watcher's answer to it. */
  readonly updateRendered: (ids: string[]) => Promise<void>;
  /** The box the transcript scrolls in, which is what the page's own moves are recorded
   *  against (`thePageLeftItThere`, `features/doc/readers-place.ts`). */
  readonly viewport: () => HTMLElement;
}

function startHarness(
  contentIds: string[],
  initialPlace: LivePlace | null = null,
  storedPending = false
): LiveFollowHarness {
  const geometry: Geometry = {
    aboveHeight: 0,
    extraHeight: 0,
    scrollTop: 0,
    viewportHeight: VIEWPORT_HEIGHT,
    viewportWidth: VIEWPORT_WIDTH,
  };
  const control: { current: LiveFollowControl | null } = { current: null };
  const places: (LivePlace | null)[] = [];
  const restoreRects = installRects(geometry);
  const restoreHitTest = installHitTest(geometry);
  const sizes = installResizeObserver();
  let props: Props = {
    contentIds,
    front: true,
    initialPlace,
    ownSendCount: 0,
    places,
    renderedIds: null,
    replayCount: 0,
    storedPending,
    viewportKey: "first",
  };
  const view = render(<Harness {...props} control={control} geometry={geometry} />);
  // Re-read on every use: a remount of the viewport leaves the first element detached.
  const element = () => view.getByTestId(VIEWPORT_TESTID);
  const read = () => {
    const current = control.current;
    if (current === null) {
      throw new Error("the harness rendered no hook");
    }
    return current;
  };
  const layout = (change: Partial<Geometry>) => {
    Object.assign(geometry, change);
    // Once layout clamps the browser's position, a later growth does not undo the clamp.
    geometry.scrollTop = element().scrollTop;
  };
  const scroll = (change: Partial<Geometry> = {}) => {
    act(() => {
      layout(change);
      element().dispatchEvent(new Event("scroll"));
    });
  };
  return {
    atEnd: () => read().atEnd,
    count: () => read().newCount,
    holdLine: (kind) => read().holdLine(kind),
    jumpToEnd: () => {
      act(() => {
        read().jumpToEnd();
      });
    },
    layout,
    placed: () => read().placed,
    position: () => element().scrollTop,
    reported: () => places,
    resize: sizes.resize,
    scroll,
    stop: () => {
      view.unmount();
      sizes.restore();
      restoreHitTest();
      restoreRects();
    },
    update: (next) => {
      props = { ...props, ...next };
      act(() => {
        view.rerender(<Harness {...props} control={control} geometry={geometry} />);
      });
    },
    updateRendered: async (renderedIds) => {
      props = { ...props, renderedIds };
      act(() => {
        view.rerender(<Harness {...props} control={control} geometry={geometry} />);
      });
      // The watcher answers the turns changing a task later, as a browser's does.
      await tick(0);
    },
    viewport: () => element(),
  };
}

/** Six turns: 600 px of content in a 300 px viewport, so the live end is `scrollTop` 300. */
const SIX = ["a", "b", "c", "d", "e", "f"];

/** Where the turn drawn under `id` stands from the viewport's top edge: the line the reader
 *  sees, read from the geometry rather than from what the hook reports. */
function offsetOf(live: LiveFollowHarness, id: string): number {
  const turn = live.viewport().querySelector(`[data-message-id="${id}"]`);
  if (turn === null) {
    throw new Error(`the harness draws no turn ${id}`);
  }
  return turn.getBoundingClientRect().top - live.viewport().getBoundingClientRect().top;
}

test("a fresh mount lands at the live end, following", () => {
  const live = startHarness([...SIX]);

  try {
    expect(live.position()).toBe(300);
    expect(live.atEnd()).toBe(true);
    expect(live.count()).toBe(0);
  } finally {
    live.stop();
  }
});

test("content arriving while following keeps the viewport at the live end", () => {
  const live = startHarness([...SIX]);

  try {
    live.update({ contentIds: [...SIX, "g"] });

    expect(live.position()).toBe(400);
    expect(live.atEnd()).toBe(true);
    expect(live.count()).toBe(0);
  } finally {
    live.stop();
  }
});

test("a scroll back stops following even though the content grew in the same event", () => {
  const live = startHarness([...SIX]);

  try {
    // The reader scrolls back while the newest turn is streaming: `scrollHeight` grows in the
    // same event that `scrollTop` falls. assistant-ui's rule, which demands an unchanged
    // `scrollHeight`, would keep following here and yank the reader down with the next turn.
    live.scroll({ extraHeight: 200, scrollTop: 200 });

    expect(live.atEnd()).toBe(false);
    expect(live.position()).toBe(200);

    live.update({ contentIds: [...SIX, "g"] });

    expect(live.position()).toBe(200);
  } finally {
    live.stop();
  }
});

test.each([100, 0])(
  "a rendered shrink releases the old range and follows the new end %i",
  (end) => {
    const live = startHarness([...SIX]);

    try {
      live.layout({ extraHeight: end - 300 });
      expect(live.position()).toBe(300);

      // ResizeObserver runs before paint. Keep following, but leave no extra range to scroll into.
      live.resize();
      const viewport = live.viewport();
      expect(viewport.scrollHeight - viewport.clientHeight).toBe(end);
      expect(live.position()).toBe(end);
      expect(live.atEnd()).toBe(true);

      live.scroll();
      expect(live.atEnd()).toBe(true);

      live.layout({ extraHeight: 10 });
      expect(live.position()).toBe(end);
      live.resize();
      expect(live.position()).toBe(310);
      expect(live.atEnd()).toBe(true);
    } finally {
      live.stop();
    }
  }
);

test("the live viewport keeps its position while a Send becomes stored", () => {
  const live = startHarness([...SIX]);
  const held = [...SIX, "send:k1"];

  try {
    live.layout({ extraHeight: 36 });
    live.update({ contentIds: held });
    const heldTop = live.position();
    expect(heldTop).toBe(436);

    // The accepted Send loses its controls before the runtime draws the stored row.
    live.layout({ extraHeight: 16 });
    live.update({ ownSendCount: 1 });
    expect(live.position()).toBe(heldTop);

    // The stored row loses the pending label but keeps its key.
    live.layout({ extraHeight: 0 });
    live.update({ contentIds: [...held] });
    expect(live.position()).toBe(heldTop);

    // Output grows before either browser callback has read the swap.
    live.layout({ extraHeight: 46 });
    expect(live.position()).toBe(heldTop);
    live.scroll();
    expect(live.atEnd()).toBe(true);

    live.resize();
    expect(live.position()).toBe(446);
    expect(live.atEnd()).toBe(true);
  } finally {
    live.stop();
  }
});

test("a reader scrolled back keeps their turn in place when a row arrives above a pending Send", () => {
  const live = startHarness([...SIX, "send:k1"]);
  const sendSelector = '[data-message-id="send:k1"]';

  try {
    // At `scrollTop` 150 the topmost turn on screen is `b`, its top 50 px above the viewport's
    // own top edge.
    live.scroll({ scrollTop: 150 });
    expect(live.atEnd()).toBe(false);
    const pending = live.viewport().querySelector(sendSelector);
    expect(pending).not.toBeNull();

    // A row that arrives before the session takes the Send is drawn above it: the Send stays last.
    live.update({ contentIds: [...SIX, "g", "send:k1"] });

    expect(live.viewport().querySelector(sendSelector)).toBe(pending);
    expect(live.position()).toBe(150);
    expect(live.atEnd()).toBe(false);
    expect(live.count()).toBe(1);
    expect(live.reported().at(-1)).toEqual({ id: "b", top: -50 });
  } finally {
    live.stop();
  }
});

test("a reader inside a long pending Send keeps their line in place when a row arrives above it", () => {
  const live = startHarness([...SIX, "send:k1"]);
  const sendSelector = '[data-message-id="send:k1"]';

  try {
    // The Send's text runs past the viewport: 1000 px of content, the live end at 700. At
    // `scrollTop` 650 the reader is inside it, its top 50 px above the viewport's own top edge.
    live.layout({ extraHeight: 300 });
    live.scroll({ scrollTop: 650 });
    expect(live.atEnd()).toBe(false);
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: -50 });
    const pending = live.viewport().querySelector(sendSelector);
    expect(pending).not.toBeNull();

    // A row that arrives before the session takes the Send is drawn above it. The viewport has
    // no browser anchoring, so only the hook keeps the text the reader is on from moving down by
    // the new row's height, and it moves the box as the page's own move.
    live.update({ contentIds: [...SIX, "g", "send:k1"] });

    expect(live.viewport().querySelector(sendSelector)).toBe(pending);
    expect(live.position()).toBe(750);
    expect(thePageLeftItThere(live.viewport())).toBe(true);
    expect(live.atEnd()).toBe(false);
    expect(live.count()).toBe(1);
    expect(offsetOf(live, "send:k1")).toBe(-50);
    live.scroll();
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: -50 });
  } finally {
    live.stop();
  }
});

test("a reader inside a long pending Send keeps their line when the row above it is drawn a commit later", async () => {
  jest.useFakeTimers();
  const live = startHarness([...SIX, "send:k1"]);

  try {
    live.layout({ extraHeight: 300 });
    live.scroll({ scrollTop: 650 });
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: -50 });

    // The runtime draws the new row a commit after the ids that carry it, in a commit that need
    // not render the hook: the row reaching the DOM is what says it is there.
    const next = [...SIX, "g", "send:k1"];
    live.update({ contentIds: next, renderedIds: [...SIX, "send:k1"] });
    expect(live.position()).toBe(650);
    await live.updateRendered(next);
    // The hook holds the line as the row reaches the DOM, before any resize reports it, and moves
    // the box as the page's own move.
    expect(live.position()).toBe(750);
    expect(thePageLeftItThere(live.viewport())).toBe(true);
    expect(offsetOf(live, "send:k1")).toBe(-50);
    live.resize();

    expect(live.position()).toBe(750);
    expect(live.atEnd()).toBe(false);
    expect(offsetOf(live, "send:k1")).toBe(-50);
  } finally {
    realClock();
    live.stop();
  }
});

test("a reader inside a long pending Send keeps their line when a row above it changes its text", async () => {
  const live = startHarness([...SIX, "send:k1"]);

  try {
    // A turn above the reader is still streaming, so its row holds text. The observer answers
    // the text's arrival before the reader scrolls back.
    const row = live.viewport().querySelector('[data-message-id="c"]');
    if (row === null) throw new Error("the harness draws no turn c");
    const text = document.createTextNode("writing…");
    row.append(text);
    await settle();
    live.layout({ extraHeight: 300 });
    live.scroll({ scrollTop: 650 });
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: -50 });

    // The turn streams on in a commit that does not render the hook: no element changes, only
    // the row's text node. The harness models its 100 px of growth above every turn. The hook
    // holds the line in the microtask after that change, before any resize reports it, and moves
    // the box as the page's own move.
    text.data = "writing… and a paragraph more";
    live.layout({ aboveHeight: 100 });
    await settle();
    expect(live.position()).toBe(750);
    expect(thePageLeftItThere(live.viewport())).toBe(true);
    expect(offsetOf(live, "send:k1")).toBe(-50);
    live.resize();

    expect(live.position()).toBe(750);
    expect(live.atEnd()).toBe(false);
    expect(offsetOf(live, "send:k1")).toBe(-50);
  } finally {
    live.stop();
  }
});

test("a reader keeps their line when a held box above them is laid out ahead of them, in the task it is laid out in", async () => {
  const live = startHarness([...SIX, "send:k1"]);

  try {
    live.layout({ extraHeight: 300 });
    live.scroll({ scrollTop: 650 });
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: -50 });

    // A held turn above the reader is laid out ahead of them (`heldLayouts`): no element or text
    // changes, only the mark its layout sets, and the box takes its words' height, 100 px more
    // than its estimate. The hook holds the line in the microtask after the mark, before any
    // resize reports it.
    drawnTurn(live, "c").setAttribute(HELD_LAYOUT_ATTRIBUTE, "");
    live.layout({ aboveHeight: 100 });
    await settle();
    expect(live.position()).toBe(750);
    expect(thePageLeftItThere(live.viewport())).toBe(true);
    expect(offsetOf(live, "send:k1")).toBe(-50);
  } finally {
    live.stop();
  }
});

function drawnTurn(live: LiveFollowHarness, id: string): Element {
  const turn = live.viewport().querySelector(`[data-message-id="${id}"]`);
  if (turn === null) throw new Error(`the harness draws no turn ${id}`);
  return turn;
}

/** A part of `id`'s turn formats to its body, so the turn is now `grown` taller than
 *  `TURN_HEIGHT`: a mutation in the turn, and the layout it makes. */
async function formatIn(live: LiveFollowHarness, grown: Record<string, number>, id: string) {
  drawnTurn(live, id).append(document.createElement("div"));
  live.layout({ grown });
  await settle();
}

// At `scrollTop` 120 the topmost turn on screen is `b`, its top 20 px above the viewport's top
// edge, and the middle of the 300 px viewport is in `c`, 80 px under it.

test("a jump among parts that format after it lands keeps what is under the middle of the viewport where it landed", async () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 120 });
    expect(live.reported().at(-1)).toEqual({ id: "b", top: -20 });

    // Each part near the landing takes a hold before it draws its body; `b`'s formats 60 px
    // taller than the text it held.
    const release = live.holdLine();
    await formatIn(live, { b: 60 }, "b");
    expect(live.position()).toBe(180);
    expect(thePageLeftItThere(live.viewport())).toBe(true);
    expect(offsetOf(live, "c")).toBe(80);
    // `b` moved with the box, and the place reported for the view's next waking is where it is.
    expect(live.reported().at(-1)).toEqual({ id: "b", top: -80 });

    // Once every part has formatted, the reader's turn is held again, from where it stands now.
    release();
    await formatIn(live, { b: 90 }, "b");
    expect(live.position()).toBe(180);
    expect(offsetOf(live, "b")).toBe(-80);
    expect(offsetOf(live, "c")).toBe(110);
  } finally {
    live.stop();
  }
});

test("the line is held while any hold is out, and taken where the reader leaves the live end", async () => {
  const live = startHarness([...SIX]);

  try {
    // A part near the live end takes its hold while the reader follows, and the reader scrolls
    // back before it lets go.
    const first = live.holdLine();
    live.scroll({ scrollTop: 120 });
    const second = live.holdLine();
    first();
    first();
    await formatIn(live, { b: 60 }, "b");
    expect(live.position()).toBe(180);
    expect(offsetOf(live, "c")).toBe(80);

    second();
    await formatIn(live, { b: 90 }, "b");
    expect(live.position()).toBe(180);
    expect(offsetOf(live, "c")).toBe(110);
  } finally {
    live.stop();
  }
});

test("a hold taken after a row above shrinks, before any observer reports it, takes the line where the reader's turn is held", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 120 });
    expect(live.reported().at(-1)).toEqual({ id: "b", top: -20 });

    // A commit that changes no element, only a style, shrinks `a` by 60 px, as the held parts
    // re-estimated at a wider column do; then a part coming near takes a hold before the resize
    // observer reports the shrink.
    live.layout({ grown: { a: -60 } });
    live.holdLine();
    live.resize();
    expect(live.position()).toBe(60);
    expect(offsetOf(live, "b")).toBe(-20);
    expect(offsetOf(live, "c")).toBe(80);
  } finally {
    live.stop();
  }
});

test("a part the reader is inside grows below the line, its turn's top kept as the part is replaced", async () => {
  const live = startHarness([...SIX]);

  try {
    // `c` draws 60 px of held reasoning over a 40 px answer. At `scrollTop` 90 the middle of the
    // viewport is in the held reasoning, and `c`'s top is 110 px under the top edge.
    const turn = drawnTurn(live, "c");
    const held = document.createElement("div");
    held.setAttribute("data-height", "60");
    const answer = document.createElement("div");
    answer.setAttribute("data-height", "40");
    turn.append(held, answer);
    await settle();
    live.scroll({ scrollTop: 90 });

    // In one commit `b` above grows 30 px and the reasoning under the middle is replaced by its
    // body, 50 px taller: what held the line is gone, and `c`, around it, keeps its place.
    live.holdLine();
    const formatted = document.createElement("div");
    formatted.setAttribute("data-height", "110");
    held.replaceWith(formatted);
    await formatIn(live, { b: 30 }, "b");
    expect(live.position()).toBe(120);
    expect(offsetOf(live, "c")).toBe(110);
    expect(answer.getBoundingClientRect().top - live.viewport().getBoundingClientRect().top).toBe(
      220
    );
  } finally {
    live.stop();
  }
});

test("a part above the line that changes height, then the part under the line replaced, keeps the reader's line", async () => {
  const live = startHarness([...SIX]);

  try {
    // `c` draws 40 px of reasoning, then 40 px of held reasoning, then a 20 px answer. At
    // `scrollTop` 120 `c`'s top is 80 px under the top edge, and the middle of the viewport is in
    // the held reasoning, 120 px under it.
    const turn = drawnTurn(live, "c");
    const parts = [40, 40, 20].map((height) => {
      const part = document.createElement("div");
      part.setAttribute("data-height", String(height));
      return part;
    });
    const [above, held] = parts;
    turn.append(...parts);
    await settle();
    live.scroll({ scrollTop: 120 });
    live.holdLine();

    // The part above formats 30 px taller: the held reasoning keeps its place.
    const taller = document.createElement("div");
    taller.setAttribute("data-height", "70");
    above.replaceWith(taller);
    await settle();
    expect(live.position()).toBe(150);
    expect(offsetOf(live, "c")).toBe(50);

    // Then the held reasoning is replaced by a body of its height, and `c` around it is held
    // where it stands now, not where it stood before the box moved.
    const formatted = document.createElement("div");
    formatted.setAttribute("data-height", "40");
    held.replaceWith(formatted);
    await settle();
    expect(live.position()).toBe(150);
    expect(offsetOf(live, "c")).toBe(50);
    expect(
      formatted.getBoundingClientRect().top - live.viewport().getBoundingClientRect().top
    ).toBe(120);
  } finally {
    live.stop();
  }
});

test("a hold the top of the scroll range cuts short leaves the reader's line where they had it", async () => {
  const live = startHarness([...SIX]);

  try {
    // At `scrollTop` 30 the middle of the viewport is in `b`, whose top is 70 px under the top
    // edge.
    live.scroll({ scrollTop: 30 });
    live.holdLine();
    // `a` formats 60 px shorter: the box can move up only 30 px, so `b` is 30 px higher.
    await formatIn(live, { a: -60 }, "a");
    expect(live.position()).toBe(0);
    expect(offsetOf(live, "b")).toBe(40);
    // `a` grows back, and `b` returns to where the reader had it.
    await formatIn(live, { a: 0 }, "a");
    expect(live.position()).toBe(30);
    expect(offsetOf(live, "b")).toBe(70);
  } finally {
    live.stop();
  }
});

test("a reader who lands at the top keeps the top while parts above the middle of the viewport format", async () => {
  const live = startHarness([...SIX]);

  try {
    // Home from further down: the top of the thread, and whatever stands above its first turn,
    // is what the reader asked to see. The middle of the viewport is in `b`.
    live.scroll({ scrollTop: 120 });
    live.scroll({ scrollTop: 0 });
    live.holdLine();
    await formatIn(live, { a: 60 }, "a");
    expect(live.position()).toBe(0);
    expect(offsetOf(live, "a")).toBe(0);
    expect(offsetOf(live, "b")).toBe(160);
  } finally {
    live.stop();
  }
});

test("an answer under the middle stays put while its own turn's reasoning above it formats", async () => {
  const live = startHarness([...SIX]);

  try {
    // `c` draws its reasoning, 60 px of held text, over a 40 px answer. At `scrollTop` 130 the
    // middle of the viewport is in the answer, 130 px under the top edge, and `c`'s top is 70 px
    // under it.
    const turn = drawnTurn(live, "c");
    const held = document.createElement("div");
    held.setAttribute("data-height", "60");
    const answer = document.createElement("div");
    answer.setAttribute("data-height", "40");
    turn.append(held, answer);
    await settle();
    live.scroll({ scrollTop: 130 });

    // The reasoning above the line swaps its text for a body 50 px taller. Holding `c`'s top
    // would leave the answer 50 px lower.
    live.holdLine();
    const formatted = document.createElement("div");
    formatted.setAttribute("data-height", "110");
    held.replaceWith(formatted);
    await settle();
    expect(live.position()).toBe(180);
    expect(answer.getBoundingClientRect().top - live.viewport().getBoundingClientRect().top).toBe(
      130
    );
    expect(offsetOf(live, "c")).toBe(20);
  } finally {
    live.stop();
  }
});

test("the reader's own scroll while parts format takes the line where they scrolled to", async () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 120 });
    live.holdLine();
    // At `scrollTop` 220 the middle of the viewport is in `d`, 80 px under the top edge.
    live.scroll({ scrollTop: 220 });
    await formatIn(live, { c: 50 }, "c");
    expect(live.position()).toBe(270);
    expect(offsetOf(live, "d")).toBe(80);
  } finally {
    live.stop();
  }
});

/** Holds the page's animation frames until `frame` runs them, so a row decides when the reader's
 *  scroll ends: in the frame of its last scroll and two more with none (`readers-scroll.ts`). */
function heldFrames(): { frame: () => void; restore: () => void } {
  const queued: FrameRequestCallback[] = [];
  const frames = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    queued.push(callback);
    return queued.length;
  });
  return {
    frame: () => {
      for (const callback of queued.splice(0)) callback(performance.now());
    },
    restore: () => frames.mockRestore(),
  };
}

test("a part that formats while the reader's wheel may still be moving the page waits for their scroll's end, and is held then where that scroll left them", async () => {
  const frames = heldFrames();
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 120 });
    live.holdLine();
    // The reader turns the wheel and their scroll moves on, `c` 70 px under the top edge and the
    // middle in it; `b` above it formats 60 px taller meanwhile. An engine that animates the wheel's
    // scroll ends it at a write of the page's, so none comes while it may still be moving.
    window.dispatchEvent(new Event("wheel"));
    live.scroll({ scrollTop: 130 });
    await formatIn(live, { b: 60 }, "b");
    expect(live.position()).toBe(130);
    expect(offsetOf(live, "c")).toBe(130);

    frames.frame();
    frames.frame();
    frames.frame();
    await settle();
    expect(live.position()).toBe(190);
    expect(offsetOf(live, "c")).toBe(70);
  } finally {
    live.stop();
    frames.restore();
  }
});

test("a part above the line in the reader's own turn that formats and lets go while their scroll may still be moving is held at that scroll's end", async () => {
  const frames = heldFrames();
  const live = startHarness([...SIX]);

  try {
    // `c` draws 60 px of held reasoning over a 40 px answer. At `scrollTop` 120 its top is 80 px
    // under the top edge, and the middle of the viewport is in the answer, 140 px under it.
    const turn = drawnTurn(live, "c");
    const held = document.createElement("div");
    held.setAttribute("data-height", "60");
    const answer = document.createElement("div");
    answer.setAttribute("data-height", "40");
    turn.append(held, answer);
    await settle();
    live.scroll({ scrollTop: 110 });
    window.dispatchEvent(new Event("wheel"));
    live.scroll({ scrollTop: 120 });
    // The reasoning comes near and holds the line, formats 60 px taller and lets go at its
    // formatted paint, all while the reader's wheel may still be moving the page.
    const release = live.holdLine();
    const formatted = document.createElement("div");
    formatted.setAttribute("data-height", "120");
    held.replaceWith(formatted);
    live.layout({});
    await settle();
    release();
    expect(live.position()).toBe(120);

    frames.frame();
    frames.frame();
    frames.frame();
    await settle();
    expect(live.position()).toBe(180);
    expect(answer.getBoundingClientRect().top - live.viewport().getBoundingClientRect().top).toBe(
      140
    );

    // With no hold out, the reader's turn is held again: the reasoning growing 30 px more moves
    // the answer under it, as at any other time.
    formatted.setAttribute("data-height", "150");
    formatted.append(document.createElement("div"));
    live.layout({});
    await settle();
    expect(live.position()).toBe(180);
    expect(answer.getBoundingClientRect().top - live.viewport().getBoundingClientRect().top).toBe(
      170
    );
  } finally {
    live.stop();
    frames.restore();
  }
});

test("growth during the reader's scroll of another box is held when that scroll ends, against the place this view held before it", async () => {
  const frames = heldFrames();
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 120 });
    live.holdLine();
    // The reader wheels another pane, and this view's `b` formats 60 px taller meanwhile.
    window.dispatchEvent(new Event("wheel"));
    document.body.dispatchEvent(new Event("scroll"));
    await formatIn(live, { b: 60 }, "b");
    expect(live.position()).toBe(120);

    frames.frame();
    frames.frame();
    frames.frame();
    await settle();
    expect(live.position()).toBe(180);
    expect(offsetOf(live, "c")).toBe(80);
  } finally {
    live.stop();
    frames.restore();
  }
});

test("a block under the reader's line that shrinks during their wheel scroll while a hold is out keeps the line once that scroll ends, so it stays put as it grows back", async () => {
  const frames = heldFrames();
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 120 });
    live.holdLine();
    // The reader's wheel leaves the middle of the viewport in `c`, 70 px under the top edge, and
    // `c` shrinks 60 px meanwhile, so the middle now stands in `d`.
    window.dispatchEvent(new Event("wheel"));
    live.scroll({ scrollTop: 130 });
    await formatIn(live, { c: -60 }, "c");
    frames.frame();
    frames.frame();
    frames.frame();
    await settle();
    expect(live.position()).toBe(130);
    expect(offsetOf(live, "c")).toBe(70);

    // `c` grows back: a line moved to `d` would carry `c` 60 px up.
    await formatIn(live, { c: 0 }, "c");
    expect(live.position()).toBe(130);
    expect(offsetOf(live, "c")).toBe(70);
  } finally {
    live.stop();
    frames.restore();
  }
});

test("a hold taken while the reader's wheel may still be moving the page, after a turn above their reading line was laid out taller, holds the words where their last scroll left them", async () => {
  const frames = heldFrames();
  const live = startHarness([...SIX]);

  try {
    // The reader's wheel leaves `c` 70 px under the top edge, the reading line, 100 px under it, in
    // `c`. Then the browser lays out `b` above it 40 px taller than it stood, as a held turn that
    // comes on screen, before a turn coming near takes its hold to swap.
    window.dispatchEvent(new Event("wheel"));
    live.scroll({ scrollTop: 130 });
    live.layout({ grown: { b: 40 } });
    live.holdLine("swap");
    expect(offsetOf(live, "c")).toBe(110);

    frames.frame();
    frames.frame();
    frames.frame();
    await settle();
    expect(offsetOf(live, "c")).toBe(70);
  } finally {
    live.stop();
    frames.restore();
  }
});

test("a press while parts format takes the line at what the reader pressed, so it stays put", async () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 120 });
    live.holdLine();
    // The reader presses in `d`, 180 px under the top edge and below the middle, and then `c`,
    // above what they pressed, formats 40 px taller.
    drawnTurn(live, "d").dispatchEvent(new Event("pointerdown", { bubbles: true }));
    await formatIn(live, { c: 40 }, "c");
    expect(live.position()).toBe(160);
    expect(offsetOf(live, "d")).toBe(180);
  } finally {
    live.stop();
  }
});

test("a press on no turn, or a key whose focus is off the screen, leaves the line where it was", async () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 120 });
    live.holdLine();
    live.viewport().dispatchEvent(new Event("pointerdown", { bubbles: true }));
    // `f` is 380 px under the top edge, below the 300 px viewport.
    drawnTurn(live, "f").dispatchEvent(new Event("keydown", { bubbles: true }));
    // `b`, above the line, and `d`, between it and `f`, each grow 30 px, and the line in `c`
    // holds: a line at `f` would move the box 60 px, and none would leave it where it is.
    await formatIn(live, { b: 30, d: 30 }, "b");
    expect(live.position()).toBe(150);
    expect(offsetOf(live, "c")).toBe(80);
  } finally {
    live.stop();
  }
});

/** The line height of a part's words in the rows below: each line of a part's text is one line of
 *  this height under the part's top. */
const WORDS_LINE_PX = 20;

/** Where the character at `offset` of `text` stands, as the browser reports it: a line under its
 *  part's top for each line break before it. */
function charTop(text: Text, offset: number): number {
  const part = text.parentElement;
  if (part === null) throw new Error("the words stand in no part");
  const breaks = text.data.slice(0, offset).split("\n").length - 1;
  return part.getBoundingClientRect().top + breaks * WORDS_LINE_PX;
}

/** The box of a range of a part's words, as a browser answers it: happy-dom answers none. */
function installWords(): () => void {
  const rects = spyOn(Range.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Range
  ) {
    const text = this.startContainer;
    return text instanceof Text ? box(charTop(text, this.startOffset), WORDS_LINE_PX) : box(0, 0);
  });
  return () => rects.mockRestore();
}

/** A part of a turn, `index` among its message's parts, drawn `height` px tall, holding `words`. */
function partOf(index: number, height: number, words = ""): HTMLElement {
  const part = document.createElement("div");
  part.setAttribute(TURN_PART_ATTRIBUTE, String(index));
  part.setAttribute("data-height", String(height));
  if (words !== "") part.append(words);
  return part;
}

/** Where `word` stands from the viewport's top edge in the words of `part`. */
function wordTop(live: LiveFollowHarness, part: Element, word: string): number {
  const text = part.firstChild;
  if (!(text instanceof Text)) throw new Error("the part holds no words");
  const range = document.createRange();
  range.setStart(text, text.data.indexOf(word));
  return range.getBoundingClientRect().top - live.viewport().getBoundingClientRect().top;
}

const ANSWER_LINES = Array.from({ length: 20 }, (_, index) => `line ${index}`);

/** The reader's own wheel to `scrollTop`, ended: the frame of its scroll and two with none
 *  (`heldFrames`). */
async function wheelTo(
  live: LiveFollowHarness,
  frames: { frame: () => void },
  scrollTop: number
): Promise<void> {
  window.dispatchEvent(new Event("wheel"));
  live.scroll({ scrollTop });
  frames.frame();
  frames.frame();
  frames.frame();
  await settle();
}

/** `c`'s full form: its reasoning 40 px taller than held, and its answer with a blank line between
 *  each two of its lines, so `line 12` stands 240 px further into the part. */
function swappedC(): HTMLElement {
  const full = document.createElement("div");
  full.setAttribute("data-message-id", "c");
  full.append(partOf(0, 100), partOf(1, 800, ANSWER_LINES.join("\n\n")));
  return full;
}

// `c` draws 60 px of reasoning, then an answer of twenty lines of words, 400 px, from 260 px into
// the transcript. At `scrollTop` 405 the reading line, 100 px under the viewport's top edge, runs
// through `line 12`, whose top stands 95 px under it, and the middle of the viewport, 150 px under
// it, through `line 14`, at 135 px.

test("a turn that swaps while the reading line the reader scrolled to stands deep in one of its tall parts keeps the words at that line where they stood, however its full form draws the words above them", async () => {
  const frames = heldFrames();
  const restoreWords = installWords();
  const live = startHarness([...SIX]);

  try {
    const held = drawnTurn(live, "c");
    held.append(partOf(0, 60), partOf(1, 400, ANSWER_LINES.join("\n")));
    await settle();
    await wheelTo(live, frames, 405);
    expect(wordTop(live, held.children[1], "line 12")).toBe(95);

    // Holding the part's top would leave `line 12` 240 px lower.
    live.holdLine("swap");
    const full = swappedC();
    held.replaceWith(full);
    await settle();
    expect(wordTop(live, full.children[1], "line 12")).toBe(95);
  } finally {
    live.stop();
    restoreWords();
    frames.restore();
  }
});

test("a turn whose contents the browser skips as it comes on screen, so a hit test lands on its own box, keeps the words at the reading line deep in its part where they stood across its swap", async () => {
  const frames = heldFrames();
  const restoreWords = installWords();
  const live = startHarness([...SIX]);

  try {
    const held = drawnTurn(live, "c");
    held.append(partOf(0, 60), partOf(1, 400, ANSWER_LINES.join("\n")));
    await settle();
    await wheelTo(live, frames, 405);
    held.setAttribute("data-skipped", "");

    live.holdLine("swap");
    const full = swappedC();
    held.replaceWith(full);
    await settle();
    expect(wordTop(live, full.children[1], "line 12")).toBe(95);
  } finally {
    live.stop();
    restoreWords();
    frames.restore();
  }
});

test("a turn that swaps after a jump none of the reader's inputs made, as a link or a find, keeps the top of the turn at the reading line where the jump put it", async () => {
  const restoreWords = installWords();
  const live = startHarness([...SIX]);

  try {
    const held = drawnTurn(live, "c");
    held.append(partOf(0, 60), partOf(1, 400, ANSWER_LINES.join("\n")));
    await settle();
    live.scroll({ scrollTop: 405 });
    expect(offsetOf(live, "c")).toBe(-205);

    // Holding the words at the reading line would carry `c` 280 px up.
    live.holdLine("swap");
    held.replaceWith(swappedC());
    await settle();
    expect(offsetOf(live, "c")).toBe(-205);
  } finally {
    live.stop();
    restoreWords();
  }
});

test("a part whose words format taller above the reader's line while a hold is out keeps the words at that line where they stood", async () => {
  const restoreWords = installWords();
  const live = startHarness([...SIX]);

  try {
    const answer = partOf(1, 400, ANSWER_LINES.join("\n"));
    drawnTurn(live, "c").append(partOf(0, 60), answer);
    await settle();
    live.scroll({ scrollTop: 405 });
    live.holdLine();
    expect(wordTop(live, answer, "line 14")).toBe(135);

    // The answer's body formats in place, a blank line between each two of its lines.
    answer.setAttribute("data-height", "800");
    answer.replaceChildren(ANSWER_LINES.join("\n\n"));
    await settle();
    expect(wordTop(live, answer, "line 14")).toBe(135);
  } finally {
    live.stop();
    restoreWords();
  }
});

/** Draws `heights` as blocks of turn `id`, each `data-height` tall: paragraphs, or held reasoning
 *  parts' blocks where `tag` says so. The turn is then as tall as they are. */
function blocksIn(
  live: LiveFollowHarness,
  id: string,
  heights: readonly number[],
  tag: "held" | "p" = "p"
): HTMLElement[] {
  const blocks = heights.map((height) => {
    const block = document.createElement(tag === "p" ? "p" : "div");
    if (tag === "held") block.setAttribute("data-markdown-held", "true");
    block.setAttribute("data-height", String(height));
    return block;
  });
  drawnTurn(live, id).append(...blocks);
  return blocks;
}

/** Where `block` stands from the viewport's top edge. */
function topOf(live: LiveFollowHarness, block: Element): number {
  return block.getBoundingClientRect().top - live.viewport().getBoundingClientRect().top;
}

/** The thread drawn at `width`, its blocks rewrapped to `heights`, as the browser reports it. */
function widen(
  live: LiveFollowHarness,
  width: number,
  heights: ReadonlyMap<HTMLElement, number>
): void {
  for (const [block, height] of heights) block.setAttribute("data-height", String(height));
  live.layout({ viewportWidth: width });
  live.resize();
}

// `c` draws three blocks 80 px tall. At `scrollTop` 230 its top is 30 px above the viewport's top
// edge, and the reading line, a third of the way down the viewport (100 px), is in its second
// block, whose top is 50 px under the top edge.

test("a change of the thread's width, and a second one after it, holds the paragraph at the reading line where it stood as the paragraphs above it rewrap", async () => {
  const live = startHarness([...SIX]);

  try {
    const [first, second] = blocksIn(live, "c", [80, 80, 80]);
    await settle();
    live.scroll({ scrollTop: 230 });

    // The first paragraph rewraps 30 px shorter in the wider thread. Holding `c`'s top would
    // leave the paragraph the reader is reading 30 px higher.
    widen(live, 150, new Map([[first, 50]]));
    expect(live.position()).toBe(200);
    expect(topOf(live, second)).toBe(50);
    expect(live.reported().at(-1)).toEqual({ id: "c", top: 0 });

    // The view takes its pane away a frame later: the thread changes width again.
    widen(
      live,
      120,
      new Map([
        [first, 65],
        [second, 90],
      ])
    );
    expect(live.position()).toBe(215);
    expect(topOf(live, second)).toBe(50);
  } finally {
    live.stop();
  }
});

test("a change of the thread's width while a part's hold on the reader's line is out holds the paragraph at the reading line, not the line under the middle", async () => {
  const live = startHarness([...SIX]);

  try {
    // The middle of the viewport, 150 px under the top edge, is in `c`'s third paragraph, whose
    // top is 130 px under it. A part coming near takes a hold on that line.
    const [first, second] = blocksIn(live, "c", [80, 80, 80]);
    await settle();
    live.scroll({ scrollTop: 230 });
    live.holdLine();

    // The first two paragraphs rewrap 30 px and 20 px shorter. Holding the third paragraph's top
    // would leave the second, under the reading line, 20 px lower.
    widen(
      live,
      150,
      new Map([
        [first, 50],
        [second, 60],
      ])
    );
    expect(live.position()).toBe(200);
    expect(topOf(live, second)).toBe(50);
  } finally {
    live.stop();
  }
});

test("a reading line in the gap between two paragraphs of a turn holds the paragraph below it across a change of the thread's width", async () => {
  const live = startHarness([...SIX]);

  try {
    // `c` draws a paragraph, a 30 px gap that is no paragraph, and two more paragraphs. At
    // `scrollTop` 200 `c`'s top is at the top edge and the reading line, 100 px under it, is in
    // the gap; the paragraph below it is 110 px under the top edge.
    const [first] = blocksIn(live, "c", [80]);
    const gap = document.createElement("div");
    gap.setAttribute("data-height", "30");
    drawnTurn(live, "c").append(gap);
    const [below] = blocksIn(live, "c", [80, 50]);
    await settle();
    live.scroll({ scrollTop: 200 });

    widen(live, 150, new Map([[first, 50]]));
    expect(live.position()).toBe(170);
    expect(topOf(live, below)).toBe(110);
  } finally {
    live.stop();
  }
});

test("a change of the thread's width holds a held reasoning part at the reading line where it stood", async () => {
  const live = startHarness([...SIX]);

  try {
    const [first, second] = blocksIn(live, "c", [80, 80, 80], "held");
    await settle();
    live.scroll({ scrollTop: 230 });

    widen(
      live,
      150,
      new Map([
        [first, 50],
        [second, 60],
      ])
    );
    expect(live.position()).toBe(200);
    expect(topOf(live, second)).toBe(50);
  } finally {
    live.stop();
  }
});

test("a change of the thread's width holds the paragraph where the last hold left it, not where the reader's scroll did", async () => {
  const live = startHarness([...SIX]);

  try {
    const [first, second] = blocksIn(live, "c", [80, 80, 80]);
    await settle();
    live.scroll({ scrollTop: 230 });

    // The first paragraph grows 20 px at the same width: `c`'s top is held, and the paragraph
    // under the reading line moves down with the growth.
    first.setAttribute("data-height", "100");
    live.layout({});
    live.resize();
    expect(live.position()).toBe(230);
    expect(topOf(live, second)).toBe(70);

    widen(live, 150, new Map([[first, 60]]));
    expect(live.position()).toBe(190);
    expect(topOf(live, second)).toBe(70);
  } finally {
    live.stop();
  }
});

test("a correction keeps the block the reader was reading though another block grows over the reading line, and a change of the thread's width holds the block they were reading", async () => {
  const live = startHarness([...SIX]);

  try {
    const [first, second] = blocksIn(live, "c", [80, 80, 80]);
    await settle();
    live.scroll({ scrollTop: 230 });

    // The first paragraph grows 60 px at the same width: `c`'s top is held, the second paragraph
    // moves down to 110 px under the top edge, and the first now stands under the reading line.
    first.setAttribute("data-height", "140");
    live.layout({});
    live.resize();
    expect(live.position()).toBe(230);
    expect(topOf(live, second)).toBe(110);

    // The first paragraph rewraps 40 px shorter in a wider thread. Holding it, as the block under
    // the reading line after the correction, would leave the second 40 px higher.
    widen(live, 150, new Map([[first, 100]]));
    expect(live.position()).toBe(190);
    expect(topOf(live, second)).toBe(110);
  } finally {
    live.stop();
  }
});

test("a correction after the block the reader was reading left the page takes the block at the reading line afresh, and a change of the thread's width holds that block", async () => {
  const live = startHarness([...SIX]);

  try {
    const [first, second] = blocksIn(live, "c", [80, 80, 80]);
    await settle();
    live.scroll({ scrollTop: 230 });

    // The second paragraph is drawn again as a new element of its height, as a turn that swaps to
    // its full form is.
    const redrawn = document.createElement("p");
    redrawn.setAttribute("data-height", "80");
    second.replaceWith(redrawn);
    await settle();

    widen(live, 150, new Map([[first, 50]]));
    expect(live.position()).toBe(200);
    expect(topOf(live, redrawn)).toBe(50);
  } finally {
    live.stop();
  }
});

test("the reader's next scroll ends a width hold: growth above their line after it moves the line with their turn's top kept", async () => {
  const live = startHarness([...SIX]);

  try {
    const [first, second] = blocksIn(live, "c", [80, 80, 80]);
    await settle();
    live.scroll({ scrollTop: 230 });
    widen(live, 150, new Map([[first, 50]]));
    expect(live.position()).toBe(200);

    // At `scrollTop` 210 `c`'s top is 10 px above the top edge and the second paragraph 40 px
    // under it. The first paragraph then grows 20 px at the same width.
    live.scroll({ scrollTop: 210 });
    first.setAttribute("data-height", "70");
    live.layout({});
    live.resize();
    expect(live.position()).toBe(210);
    expect(offsetOf(live, "c")).toBe(-10);
    expect(topOf(live, second)).toBe(60);
  } finally {
    live.stop();
  }
});

test("a change of the thread's width while the reader's own scroll may still be moving is held at that scroll's end, where their last scroll left the paragraph", async () => {
  const frames = heldFrames();
  const live = startHarness([...SIX]);

  try {
    const [first, second] = blocksIn(live, "c", [80, 80, 80]);
    await settle();
    live.scroll({ scrollTop: 230 });
    // The reader turns the wheel, and their scroll leaves the second paragraph 40 px under the
    // top edge; the thread widens meanwhile.
    window.dispatchEvent(new Event("wheel"));
    live.scroll({ scrollTop: 240 });
    widen(live, 150, new Map([[first, 50]]));
    expect(live.position()).toBe(240);

    frames.frame();
    frames.frame();
    frames.frame();
    await settle();
    expect(live.position()).toBe(210);
    expect(topOf(live, second)).toBe(40);
  } finally {
    live.stop();
    frames.restore();
  }
});

test("a view that comes back in front at a new width holds the paragraph at the reading line where the reader left it", async () => {
  const live = startHarness([...SIX]);

  try {
    const [first, second] = blocksIn(live, "c", [80, 80, 80]);
    await settle();
    live.scroll({ scrollTop: 230 });

    live.update({ front: false });
    widen(live, 150, new Map([[first, 50]]));
    live.update({ front: true });
    live.resize();
    expect(live.position()).toBe(200);
    expect(topOf(live, second)).toBe(50);
  } finally {
    live.stop();
  }
});

test("a change of the thread's width that clamps the box at the live end before it is reported holds the paragraph at the reading line where it stood", async () => {
  const live = startHarness([...SIX]);

  try {
    // `e` draws three blocks 80 px tall, and the live end is at `scrollTop` 440. At 430 `e`'s top
    // is 30 px above the top edge, and its second block, under the reading line, 50 px under it.
    const [first, second] = blocksIn(live, "e", [80, 80, 80]);
    await settle();
    live.scroll({ scrollTop: 430 });

    // Every turn above rewraps 50 px shorter and `e`'s first block 30 px: the live end is at 210,
    // and the browser clamps the box there before it reports the new width, then queues the
    // clamp's scroll event.
    first.setAttribute("data-height", "50");
    live.layout({ grown: { a: -50, b: -50, c: -50, d: -50 }, viewportWidth: 150 });
    expect(live.position()).toBe(210);
    live.resize();
    live.scroll();
    expect(live.position()).toBe(200);
    expect(topOf(live, second)).toBe(50);
    expect(live.atEnd()).toBe(false);
  } finally {
    live.stop();
  }
});

test("a reader at the live end stays at the live end as the thread changes width", () => {
  const live = startHarness([...SIX]);

  try {
    expect(live.position()).toBe(300);
    live.layout({ grown: { a: -30, b: -30 }, viewportWidth: 150 });
    live.resize();
    expect(live.position()).toBe(240);
    expect(live.atEnd()).toBe(true);
  } finally {
    live.stop();
  }
});

test("a resize that arrives before the reader's own scroll leaves that scroll theirs", () => {
  const live = startHarness([...SIX, "send:k1"]);

  try {
    live.layout({ extraHeight: 300 });
    live.scroll({ scrollTop: 650 });
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: -50 });

    // The reader scrolls up inside the Send, and the browser reports a resize before the scroll
    // event: the Send is no longer where the hook remembered it, and putting it back there would
    // take the reader's own scroll away.
    live.layout({ scrollTop: 600 });
    live.resize();
    expect(live.position()).toBe(600);

    // Their scroll arrives, and the place held from then on is the one they scrolled to.
    live.scroll();
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: 0 });
    live.update({ contentIds: [...SIX, "g", "send:k1"] });
    expect(live.position()).toBe(700);
    expect(offsetOf(live, "send:k1")).toBe(0);
  } finally {
    live.stop();
  }
});

test("the scroll event of the hook's own hold, arriving after a row above grew, leaves the reader's line theirs", () => {
  const live = startHarness([...SIX, "send:k1"]);

  try {
    live.layout({ extraHeight: 300 });
    live.scroll({ scrollTop: 650 });
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: -50 });

    // A row arrives above the Send. The hook holds the reader's line against it, and the browser
    // queues a scroll event for the move.
    live.update({ contentIds: [...SIX, "g", "send:k1"] });
    expect(live.position()).toBe(750);
    expect(offsetOf(live, "send:k1")).toBe(-50);

    // A row above grows before that event is dispatched, with no change to the DOM, as a picture
    // loads: the event arrives with the box where the hook left it and the Send 100 px lower. It
    // is the page's own move, not the reader's: their place stays the Send's line, and the resize
    // puts that line back.
    live.layout({ aboveHeight: 100 });
    live.scroll();
    expect(live.position()).toBe(750);
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: -50 });

    live.resize();
    expect(live.position()).toBe(850);
    expect(live.atEnd()).toBe(false);
    expect(offsetOf(live, "send:k1")).toBe(-50);
  } finally {
    live.stop();
  }
});

test.each(["scroll first", "resize first"] as const)(
  "opening the keyboard follows the final end after the overlay moved to an intermediate end: %s",
  (order) => {
    const live = startHarness([...SIX]);

    try {
      const viewport = live.viewport();
      live.layout({ extraHeight: 4_360, viewportHeight: 500 });
      live.resize(viewport);
      expect(live.position()).toBe(4_460);

      live.layout({ viewportHeight: 337 });
      restoreKeyboardLiveEnd(viewport);
      expect(live.position()).toBe(4_623);
      expect(thePageLeftItThere(viewport)).toBe(true);
      live.layout({ viewportHeight: 314 });

      if (order === "scroll first") {
        live.scroll();
        expect(live.atEnd()).toBe(true);
      }
      live.resize(viewport);
      if (order === "resize first") live.scroll();

      expect(live.position()).toBe(4_646);
      expect(live.atEnd()).toBe(true);
      expect(live.reported().at(-1)).toBeNull();
    } finally {
      live.stop();
    }
  }
);

test.each(["scroll first", "resize first"] as const)(
  "a reader returning to an old keyboard placement short of the live end stops following: %s",
  (order) => {
    const live = startHarness([...SIX]);

    try {
      const viewport = live.viewport();
      live.layout({ viewportHeight: 250 });
      restoreKeyboardLiveEnd(viewport);
      expect(live.position()).toBe(350);

      // The reader moved before any callback could acknowledge that placement.
      live.scroll({ scrollTop: 300 });
      expect(live.atEnd()).toBe(true);
      live.layout({ extraHeight: 50 });
      viewport.scrollTop = 350;
      expect(thePageLeftItThere(viewport)).toBe(true);

      if (order === "scroll first") live.scroll();
      live.resize(viewport);
      if (order === "resize first") live.scroll();

      expect(live.position()).toBe(350);
      expect(live.atEnd()).toBe(false);
      expect(live.reported().at(-1)).toEqual({ id: "d", top: -50 });
    } finally {
      live.stop();
    }
  }
);

test("a scroll past the old live end stays put when it stops above the new end", () => {
  const live = startHarness([...SIX]);

  try {
    live.layout({ extraHeight: 100 });
    live.viewport().scrollTop = 350;
    live.resize();

    expect(live.position()).toBe(350);
    expect(live.atEnd()).toBe(false);
    expect(live.reported().at(-1)).toEqual({ id: "d", top: -50 });
  } finally {
    live.stop();
  }
});

test.each([
  ...[
    { name: "the integer end", top: 300 },
    { name: "one CSS pixel short after End at scale 1", top: 299 },
    { name: "a fractional end at scale 2", top: 299.5 },
  ].map(({ name, top }) => ({
    name,
    top: 310,
    following: true,
    observe(live: LiveFollowHarness) {
      live.scroll({ scrollTop: top });
      expect(live.atEnd()).toBe(true);
      live.scroll({ scrollTop: 100 });
      expect(live.atEnd()).toBe(false);
      live.scroll({ scrollTop: top });
      expect(live.atEnd()).toBe(true);
      expect(live.position()).toBe(top);
      live.layout({ extraHeight: 10 });
      live.resize();
    },
  })),
  // One browser probe sample per scale: the rounded end is over a pixel past the limit,
  // but the gap from the two boxes is less than a pixel.
  ...[
    {
      scale: 1.25,
      viewportHeight: 400.411,
      boxEnd: 2_325.1500549316406,
      integerEnd: 2_326,
      top: 2_324.800048828125,
    },
    {
      scale: 1.5,
      viewportHeight: 400.411,
      boxEnd: 2_323.125,
      integerEnd: 2_324,
      top: 2_322.666748046875,
    },
    {
      scale: 1.75,
      viewportHeight: 400.411,
      boxEnd: 2_323.2589416503906,
      integerEnd: 2_324,
      top: 2_322.857177734375,
    },
    {
      scale: 2.25,
      viewportHeight: 402.466,
      boxEnd: 2_321.0554809570312,
      integerEnd: 2_322,
      top: 2_320.888916015625,
    },
  ].map(({ scale, viewportHeight, boxEnd, integerEnd, top }) => {
    const extraHeight = viewportHeight + boxEnd - SIX.length * TURN_HEIGHT;
    const growth = 120;
    return {
      name: `a return to the fractional end at scale ${scale}`,
      top: top + growth,
      following: true,
      observe(live: LiveFollowHarness) {
        live.layout({ deviceScale: scale, extraHeight, viewportHeight });
        live.resize();
        live.scroll({ scrollTop: top - 300 });
        expect(live.atEnd()).toBe(false);

        const viewport = live.viewport();
        expect(viewport.scrollHeight - viewport.clientHeight).toBe(integerEnd);
        live.scroll({ scrollTop: viewport.scrollHeight });
        expect(live.position()).toBe(top);
        expect(live.atEnd()).toBe(true);

        live.layout({ extraHeight: extraHeight + growth });
        expect(live.position()).toBe(top);
        live.resize();
      },
    };
  }),
  ...[
    { name: "more than one CSS pixel short without a height change", top: 298.5, extraHeight: 0 },
    { name: "more than one CSS pixel short after content shrinks", top: 262.5, extraHeight: -36 },
  ].map(({ name, top, extraHeight }) => ({
    name,
    top,
    following: false,
    observe(live: LiveFollowHarness) {
      live.layout({ extraHeight });
      live.viewport().scrollTop = top;
      live.resize();
      expect(live.atEnd()).toBe(false);
      live.scroll();
      live.layout({ extraHeight: 10 });
      live.resize();
    },
  })),
  {
    name: "a viewport that grows to fit the whole transcript",
    top: 0,
    following: true,
    observe(live: LiveFollowHarness) {
      live.scroll({ scrollTop: 100 });
      expect(live.atEnd()).toBe(false);
      live.layout({ viewportHeight: 650 });
      live.resize(live.viewport());
    },
  },
  {
    name: "a keyboard placement before the viewport finishes shrinking",
    top: 375,
    following: true,
    observe(live: LiveFollowHarness) {
      live.scroll({ scrollTop: 299.5 });
      const viewport = live.viewport();
      expect(atLiveEnd(viewport)).toBe(true);
      live.layout({ viewportHeight: 250 });
      restoreKeyboardLiveEnd(viewport);
      expect(live.position()).toBe(350);
      live.layout({ viewportHeight: 225 });
      live.scroll();
      expect(live.atEnd()).toBe(true);
      live.resize(viewport);
    },
  },
  ...[
    { name: "a shrink and growth in the same task", change: { extraHeight: -36 }, commit: true },
    { name: "content shrinks and then grows before resize", change: { extraHeight: -36 } },
    { name: "viewport grows before content grows", change: { viewportHeight: 336 } },
  ].map(({ name, change, commit }) => ({
    name,
    top: 310,
    following: true,
    observe(live: LiveFollowHarness) {
      live.layout(change);
      if (commit) live.update({ contentIds: [...SIX] });
      expect(live.position()).toBe(300);
      live.layout({ extraHeight: 10, viewportHeight: VIEWPORT_HEIGHT });
      expect(live.position()).toBe(300);
      live.resize();
    },
  })),
  {
    name: "a shrink while following",
    top: 264,
    following: true,
    observe(live: LiveFollowHarness) {
      live.layout({ extraHeight: -36 });
      live.scroll();
      expect(live.position()).toBe(300);
      live.resize();
      const viewport = live.viewport();
      expect(viewport.scrollHeight - viewport.clientHeight).toBe(264);
    },
  },
  ...(["before scroll", "after scroll", "with resize before scroll"] as const).map((order) => ({
    name: `a programmatic scroll to an older turn: growth ${order}`,
    top: 264,
    following: false,
    observe(live: LiveFollowHarness) {
      expect(live.atEnd()).toBe(true);
      // A real scroll can precede the observer as well as its own scroll event.
      live.viewport().scrollTop = 264;
      if (order !== "after scroll") live.layout({ extraHeight: 10 });
      if (order === "with resize before scroll") live.resize();
      live.scroll();
      expect(live.atEnd()).toBe(false);
      if (order === "after scroll") live.layout({ extraHeight: 10 });
      live.resize();
      expect(live.reported().at(-1)).toEqual({ id: "c", top: -64 });
    },
  })),
  ...(["scroll first", "resize first"] as const).map((order) => ({
    name: `a programmatic scroll to the exact smaller end: ${order}`,
    top: 410,
    following: true,
    observe(live: LiveFollowHarness) {
      live.layout({ extraHeight: -36 });
      expect(live.position()).toBe(300);
      // The reservation still holds the old range. This scroll lands at the real end.
      const viewport = live.viewport();
      viewport.scrollTop = 264;
      if (order === "scroll first") live.scroll();
      else live.resize();

      expect(live.position()).toBe(264);
      expect(live.atEnd()).toBe(true);
      expect(atLiveEnd(viewport)).toBe(true);
      expect(live.reported().at(-1)).toBeNull();
      expect(thePageLeftItThere(viewport)).toBe(false);

      if (order === "scroll first") live.resize();
      else live.scroll();

      live.update({ contentIds: [...SIX, "g"] });
      expect(live.position()).toBe(364);
      live.layout({ extraHeight: 10 });
      live.resize();
      expect(live.count()).toBe(0);
    },
  })),
])("the live-end rule: $name", ({ top, following, observe }) => {
  const live = startHarness([...SIX]);

  try {
    observe(live);
    expect(live.position()).toBe(top);
    expect(live.atEnd()).toBe(following);
    expect(atLiveEnd(live.viewport())).toBe(following);
    expect(live.reported().at(-1) === null).toBe(following);
  } finally {
    live.stop();
  }
});

test("the count holds the ids the reader has not seen", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 100 });
    expect(live.atEnd()).toBe(false);
    expect(live.count()).toBe(0);

    live.update({ contentIds: [...SIX, "g"] });
    expect(live.count()).toBe(1);

    // The same turn re-rendered under its own id as its text grows: still one new turn.
    live.update({ contentIds: [...SIX, "g"] });
    expect(live.count()).toBe(1);

    // The oldest turn left the list; it was seen, and it is simply absent.
    live.update({ contentIds: ["b", "c", "d", "e", "f", "g"] });
    expect(live.count()).toBe(1);
    expect(live.position()).toBe(0);
    expect(offsetOf(live, "b")).toBe(0);
  } finally {
    live.stop();
  }
});

test("scrolling back to the live end clears the count and resumes following", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 100 });
    live.update({ contentIds: [...SIX, "g"] });
    expect(live.count()).toBe(1);

    live.scroll({ scrollTop: 400 });

    expect(live.atEnd()).toBe(true);
    expect(live.count()).toBe(0);
    expect(live.position()).toBe(400);
    expect(thePageLeftItThere(live.viewport())).toBe(false);
  } finally {
    live.stop();
  }
});

test("a viewport-only resize to zero scroll range resumes following", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 100 });
    live.update({ contentIds: [...SIX, "g"] });
    expect(live.atEnd()).toBe(false);
    expect(live.count()).toBe(1);

    // The transcript hasn't changed. The viewport now fits it, without another scroll event.
    live.layout({ viewportHeight: 750 });
    live.resize(live.viewport());
    expect(live.position()).toBe(0);
    expect(live.atEnd()).toBe(true);
    expect(live.count()).toBe(0);
    expect(live.reported().at(-1)).toBeNull();

    live.update({ contentIds: [...SIX, "g", "h"] });
    expect(live.position()).toBe(50);
    expect(live.atEnd()).toBe(true);
    expect(live.count()).toBe(0);
  } finally {
    live.stop();
  }
});

test("jumpToEnd clears the count and resumes following", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 100 });
    live.update({ contentIds: [...SIX, "g"] });
    expect(live.count()).toBe(1);

    live.jumpToEnd();

    expect(live.position()).toBe(400);
    expect(live.atEnd()).toBe(true);
    expect(live.count()).toBe(0);
  } finally {
    live.stop();
  }
});

test("an own send forces the live end", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 100 });
    expect(live.atEnd()).toBe(false);

    // The send's own callback can land a render before the message it sent reaches the
    // transcript, so the bump alone follows.
    live.update({ ownSendCount: 1 });
    expect(live.position()).toBe(300);
    expect(live.atEnd()).toBe(true);

    live.scroll({ scrollTop: 100 });
    expect(live.atEnd()).toBe(false);

    // A second send from where the reader has scrolled back to does the same.
    live.update({ ownSendCount: 2 });
    expect(live.position()).toBe(300);
    expect(live.atEnd()).toBe(true);

    // A later layout change is not another acceptance and does not force a second jump.
    live.scroll({ scrollTop: 100 });
    live.layout({ extraHeight: -36 });
    live.resize();
    expect(live.position()).toBe(100);
    expect(live.atEnd()).toBe(false);
  } finally {
    live.stop();
  }
});

test("a rebuild that still holds the remembered turn keeps it where the reader had it", () => {
  const live = startHarness([...SIX]);

  try {
    // At `scrollTop` 150 the topmost turn on screen is `b`, its top 50 px above the viewport's
    // own top edge.
    live.scroll({ scrollTop: 150 });
    expect(live.atEnd()).toBe(false);

    // The replay drops the oldest turn and brings a newer one, so `b` is now the first turn in
    // the list: holding `scrollTop` at 150 would put it 150 px above the screen instead of 50.
    live.update({ contentIds: ["b", "c", "d", "e", "f", "g"], replayCount: 1 });

    expect(live.position()).toBe(50);
    expect(live.atEnd()).toBe(false);
    expect(live.count()).toBe(1);
  } finally {
    live.stop();
  }
});

test("a rebuild that restores the reader at the live end resumes following", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 150 });
    expect(live.atEnd()).toBe(false);

    // The anchor survives but its old offset is no longer reachable.
    live.update({ contentIds: ["a", "b", "c", "d"], replayCount: 1 });
    expect(live.position()).toBe(100);
    expect(live.atEnd()).toBe(true);
    expect(live.reported().at(-1)).toBeNull();
  } finally {
    live.stop();
  }
});

test("a rebuild that dropped the remembered turn goes to the live end", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 150 });
    expect(live.atEnd()).toBe(false);

    // The replay's budget dropped everything the reader was on, `b` included.
    live.update({ contentIds: ["d", "e", "f", "g", "h", "i"], replayCount: 1 });

    expect(live.position()).toBe(300);
    expect(live.atEnd()).toBe(true);
    expect(live.count()).toBe(0);
  } finally {
    live.stop();
  }
});

test("a reader's scroll back after a rebuild that moved them nowhere is still theirs", () => {
  const live = startHarness([...SIX]);

  try {
    // A reconnect whose replay is exactly what is on screen, with the reader at the live end:
    // the settle compensates by nothing, so no scroll event answers it. Whatever a rebuild just
    // did, the next scroll is the reader's own and must be read as one.
    live.update({ contentIds: [...SIX], replayCount: 1 });
    expect(live.position()).toBe(300);
    expect(live.atEnd()).toBe(true);

    live.scroll({ scrollTop: 100 });

    expect(live.atEnd()).toBe(false);
    expect(live.position()).toBe(100);
  } finally {
    live.stop();
  }
});

test("a reader's scroll back after a shrink they did not cause still stops following", () => {
  const live = startHarness([...SIX]);

  try {
    // The transcript reflows to fit its wider viewport. Only the observer moves the viewport
    // to the shorter end; it keeps following.
    live.layout({ extraHeight: -200 });
    live.resize();
    expect(live.atEnd()).toBe(true);
    expect(live.position()).toBe(100);

    // The reader then scrolls back deliberately. Nothing the shrink did carries over to this
    // event.
    live.scroll({ scrollTop: 0 });

    expect(live.atEnd()).toBe(false);
    expect(live.position()).toBe(0);
  } finally {
    live.stop();
  }
});

test("a replaced viewport element still answers the reader's scroll", () => {
  const live = startHarness([...SIX]);

  try {
    const oldViewport = live.viewport();
    // The error boundary around the transcript renders a fresh node once a reset clears the
    // error it held. The hook is still mounted, and the listener it bound to the old node is
    // gone with it.
    live.update({ viewportKey: "second" });
    expect(live.position()).toBe(300);
    expect(live.atEnd()).toBe(true);

    // A scroll event from the detached node belongs to the old viewport.
    Object.defineProperty(oldViewport, "scrollTop", { value: 100 });
    act(() => {
      oldViewport.dispatchEvent(new Event("scroll"));
    });
    live.layout({ extraHeight: -36 });
    expect(live.position()).toBe(300);
    live.layout({ extraHeight: 0 });
    live.resize();
    expect(live.position()).toBe(300);
    expect(live.atEnd()).toBe(true);

    live.scroll({ scrollTop: 100 });

    expect(live.atEnd()).toBe(false);
    expect(live.position()).toBe(100);
  } finally {
    live.stop();
  }
});

test("a rebuild while following stays at the live end", () => {
  const live = startHarness([...SIX]);

  try {
    live.update({ contentIds: ["c", "d", "e", "f", "g", "h", "i", "j"], replayCount: 1 });

    expect(live.position()).toBe(500);
    expect(live.atEnd()).toBe(true);
    expect(live.count()).toBe(0);
  } finally {
    live.stop();
  }
});

test("a rebuild whose turns reach the DOM a commit later still holds the remembered turn", async () => {
  jest.useFakeTimers();
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 150 });

    // assistant-ui applies a rebuilt transcript in a passive effect (`useExternalStoreRuntime`),
    // so this render carries the new ids while the DOM still holds the old turns: compensating
    // against what is on screen would move the reader by nothing and leave their place where the
    // rebuild put it. The rebuild waits.
    live.update({
      contentIds: ["b", "c", "d", "e", "f", "g"],
      renderedIds: [...SIX],
      replayCount: 1,
    });

    expect(live.position()).toBe(150);
    expect(live.atEnd()).toBe(false);

    await live.updateRendered(["b", "c", "d", "e", "f", "g"]);

    expect(live.position()).toBe(50);
    expect(live.atEnd()).toBe(false);
    expect(live.count()).toBe(1);
  } finally {
    realClock();
    live.stop();
  }
});

test("a rebuild whose turns reach the DOM a commit later still finds the reader's turn gone", async () => {
  jest.useFakeTimers();
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 150 });

    // The replay's budget dropped `b`, but the DOM still shows it: judging the rebuild here
    // would find the reader's turn alive and keep a place that is about to vanish.
    live.update({ contentIds: ["d", "e", "f", "g", "h"], renderedIds: [...SIX], replayCount: 1 });

    expect(live.position()).toBe(150);
    expect(live.atEnd()).toBe(false);

    await live.updateRendered(["d", "e", "f", "g", "h"]);

    expect(live.position()).toBe(200);
    expect(live.atEnd()).toBe(true);
    expect(live.count()).toBe(0);
  } finally {
    realClock();
    live.stop();
  }
});

test("the jump to the live end is the page's own move, and the reader's scroll is not", () => {
  const live = startHarness([...SIX]);

  try {
    // The mount's own landing at the live end, written through the one call that records it
    // (`putTheBoxAt`, `features/doc/readers-place.ts`): the transcript moving itself to follow
    // what the session is writing is the page moving what it draws, so a landing correction
    // watching this box goes on watching (`refocus-when-settled.ts`).
    expect(live.position()).toBe(300);
    expect(thePageLeftItThere(live.viewport())).toBe(true);

    // The reader scrolls back: the box stands where none of the page's own calls left it.
    live.scroll({ scrollTop: 100 });
    expect(thePageLeftItThere(live.viewport())).toBe(false);

    // Jump to latest is the page's own move again.
    live.jumpToEnd();
    expect(thePageLeftItThere(live.viewport())).toBe(true);
  } finally {
    live.stop();
  }
});

test("a rebuild putting the remembered turn back is the page's own move", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 150 });
    expect(thePageLeftItThere(live.viewport())).toBe(false);

    // The compensation that holds the reader's turn where they had it across a replay goes
    // through the recorded call too (`moveTheBox`), so no landing correction watching this box
    // reads it as the reader taking the transcript over.
    live.update({ contentIds: ["b", "c", "d", "e", "f", "g"], replayCount: 1 });

    expect(live.position()).toBe(50);
    expect(thePageLeftItThere(live.viewport())).toBe(true);
  } finally {
    live.stop();
  }
});

// What a view that slept and woke does (R2): the place is the store's, not something measured
// afresh, so the reader is put back on the turn they were reading instead of at the live end.
test("a view that wakes with a place starts on that turn, counting nothing new", () => {
  // `c` is the third turn, so its top sits 10 px above the viewport's top edge at `scrollTop`
  // 210 - where this reader left it.
  const live = startHarness([...SIX], { id: "c", top: -10 });

  try {
    expect(live.position()).toBe(210);
    expect(live.atEnd()).toBe(false);
    // The turns it woke to are the ones it was left with, not news.
    expect(live.count()).toBe(0);

    live.update({ contentIds: [...SIX, "g"] });
    expect(live.position()).toBe(210);
    expect(live.count()).toBe(1);
  } finally {
    live.stop();
  }
});

// The waking view the shell really mounts (R2): its session's replay is a round trip away, so
// the first commit draws no turn at all. An empty scroller is trivially at its live end, and
// reading it as the reader following threw their place away - the browser case of INFRA-812's
// k2 found every woken view back at the live end with its draft intact and its place gone. The
// place is kept until the turns are drawn, and settled in the commit that draws them.
test("a view that wakes before its turns arrive still lands on the turn it was left on", async () => {
  jest.useFakeTimers();
  const live = startHarness([], { id: "c", top: -10 });

  try {
    // Nothing drawn and nothing given: the hook decides nothing. The place is the store's and
    // it has nothing to tell it - above all not the `null` that forgetting it looks like.
    live.resize(live.viewport());
    expect(live.atEnd()).toBe(false);
    expect(live.reported()).toEqual([]);

    // The session answers; assistant-ui applies the turns one commit later.
    live.update({ contentIds: [...SIX], renderedIds: [], replayCount: 1 });
    expect(live.atEnd()).toBe(false);

    await live.updateRendered([...SIX]);

    expect(live.position()).toBe(210);
    expect(live.atEnd()).toBe(false);
    // What it woke to is what the reader was left with, not news.
    expect(live.count()).toBe(0);
    expect(live.reported()).toEqual([]);

    live.update({ contentIds: [...SIX, "g"] });
    expect(live.position()).toBe(210);
    expect(live.count()).toBe(1);
  } finally {
    realClock();
    live.stop();
  }
});

test("a view that wakes at a stored place reports the reader placed only once the replay has drawn their turn back where they left it", async () => {
  jest.useFakeTimers();
  const live = startHarness([], { id: "c", top: -10 });

  try {
    expect(live.placed()).toBe(false);

    // The session answers; assistant-ui applies the turns one commit later.
    live.update({ contentIds: [...SIX], renderedIds: [], replayCount: 1 });
    expect(live.placed()).toBe(false);

    await live.updateRendered([...SIX]);

    expect(offsetOf(live, "c")).toBe(-10);
    expect(live.placed()).toBe(true);
  } finally {
    realClock();
    live.stop();
  }
});

test("a waking Send anchor waits for its stored row even after the live replay", async () => {
  jest.useFakeTimers();
  const place = { dispatchTurn: "dispatch:m1", id: "send:k1", top: -10 };
  const live = startHarness([], place, true);

  try {
    live.update({ contentIds: [...SIX], replayCount: 1 });
    live.viewport().scrollTop = 300;
    live.resize(live.viewport());
    expect(live.atEnd()).toBe(false);
    expect(live.reported()).toEqual([]);
    live.scroll();
    expect(live.atEnd()).toBe(false);
    expect(live.reported()).toEqual([]);

    const stored = ["a", "b", "dispatch:m1", "d", "e", "f"];
    live.update({ contentIds: stored, renderedIds: [...SIX], storedPending: false });
    await live.updateRendered(stored);
    expect(live.position()).toBe(210);
    expect(live.atEnd()).toBe(false);
    expect(live.count()).toBe(0);
  } finally {
    realClock();
    live.stop();
  }
});

test("a Send anchor prefers its still-mounted turn to the stored fallback", () => {
  const live = startHarness(["a", "dispatch:m1", "send:k1", "d", "e", "f"], {
    dispatchTurn: "dispatch:m1",
    id: "send:k1",
    top: -10,
  });
  try {
    expect(live.position()).toBe(210);
    expect(live.atEnd()).toBe(false);
  } finally {
    live.stop();
  }
});

test("an answered Dispatch read with neither Send anchor restores the live end", () => {
  const live = startHarness(
    [...SIX],
    { dispatchTurn: "dispatch:m1", id: "send:k1", top: -10 },
    true
  );
  try {
    expect(live.atEnd()).toBe(false);
    live.update({ storedPending: false });
    expect(live.position()).toBe(300);
    expect(live.atEnd()).toBe(true);
  } finally {
    live.stop();
  }
});

// The view the reader left (R2, D6): the shell keeps it mounted for the watch window, laid out
// over the page rather than in it, so its scroller is suddenly another size and the browser
// clamps a reader who had scrolled back. None of that is the reader, who is on another page -
// before this, that clamp arrived as a scroll at the live end and the view forgot where they
// were, which the browser case of INFRA-812's k2 found for a view left behind for a moment.
test("a view left behind the one in front keeps its place through the shell's own resize", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 150 });
    expect(live.reported().at(-1)).toEqual({ id: "b", top: -50 });

    // Left behind: the shell lays it out over the page, the content fits its new box, and the
    // clamp arrives as a scroll of the viewport's own.
    live.update({ front: false });
    live.scroll({ extraHeight: -400, scrollTop: 0 });
    live.resize();

    expect(live.reported().at(-1)).toEqual({ id: "b", top: -50 });
    expect(live.atEnd()).toBe(false);

    // Back in front, in the box it has then: the reader is on the turn they were reading.
    live.scroll({ extraHeight: 0 });
    live.update({ front: true });
    expect(live.position()).toBe(150);
    expect(live.atEnd()).toBe(false);
  } finally {
    live.stop();
  }
});

test("a rebuild that finishes behind the front view does not clear its saved place", async () => {
  jest.useFakeTimers();
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 150 });
    const rebuilt = ["d", "e", "f"];
    live.update({ contentIds: rebuilt, renderedIds: [...SIX], replayCount: 1 });
    live.update({ front: false });
    await live.updateRendered(rebuilt);
    live.resize();
    expect(live.reported().at(-1)).toEqual({ id: "b", top: -50 });
    expect(live.atEnd()).toBe(false);

    live.update({ contentIds: [...SIX], renderedIds: null });
    live.update({ front: true });
    expect(live.position()).toBe(150);
    expect(live.atEnd()).toBe(false);
  } finally {
    realClock();
    live.stop();
  }
});

test("a following view reserves no range behind the front view and takes the real end on return", () => {
  const live = startHarness([...SIX]);

  try {
    live.update({ front: false });
    live.scroll({ extraHeight: -36 });
    live.resize();
    expect(live.position()).toBe(264);
    expect(live.atEnd()).toBe(true);

    live.layout({ extraHeight: 10 });
    live.update({ front: true });
    expect(live.position()).toBe(310);
    live.layout({ extraHeight: -36 });
    expect(live.position()).toBe(310);
  } finally {
    live.stop();
  }
});

test("the place the reader holds is reported, and cleared once they follow again", () => {
  const live = startHarness([...SIX]);

  try {
    // A mount at the live end is a reader with no place: the store keeps none for it.
    expect(live.reported().at(-1)).toBeNull();

    live.scroll({ scrollTop: 150 });
    expect(live.reported().at(-1)).toEqual({ id: "b", top: -50 });

    live.scroll({ scrollTop: 250 });
    expect(live.reported().at(-1)).toEqual({ id: "c", top: -50 });

    live.jumpToEnd();
    expect(live.reported().at(-1)).toBeNull();
  } finally {
    live.stop();
  }
});
