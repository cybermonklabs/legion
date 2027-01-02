import { expect, jest, spyOn, test } from "bun:test";
import { act, render } from "@testing-library/react";
import { type ReactNode, useCallback, useImperativeHandle, useRef, useState } from "react";

import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { thePageLeftItThere } from "../doc/readers-place";
import type { LivePlace } from "./live-views";
import {
  atLiveEnd,
  LIVE_SCROLL_FLOOR,
  type LiveFollowControl,
  restoreKeyboardLiveEnd,
  ScrollBeforeRows,
  useLiveFollow,
} from "./use-live-follow";

const TURN_HEIGHT = 100;
const TURN_SELECTOR = "[data-message-id]";
const VIEWPORT_HEIGHT = 300;
const VIEWPORT_TESTID = "live-viewport";
const VIEWPORT_TOP = 50;

interface Geometry {
  aboveHeight: number;
  deviceScale?: number;
  extraHeight: number;
  grown?: Readonly<Record<string, number>>;
  scrollTop: number;
  viewportHeight: number;
}

interface Props {
  contentIds: string[];
  front: boolean;
  heights: Readonly<Record<string, number>>;
  historyPages: number;
  initialPlace: LivePlace | null;
  places: (LivePlace | null)[];
  ownSendCount: number;
  replayCount: number;
  renderedIds: string[] | null;
  storedPending: boolean;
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

function partsOf(turn: Element): Element[] {
  return [...turn.children].filter((child) => child.hasAttribute("data-height"));
}

function heightOf(part: Element): number {
  return Number(part.getAttribute("data-height"));
}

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
  geometry.scrollTop = 0;
  const floor = () => {
    const spacer = node.querySelector<HTMLElement>("[data-floor-spacer]");
    return Number.parseFloat(spacer?.style.getPropertyValue(LIVE_SCROLL_FLOOR) ?? "") || 0;
  };
  const clamp = (top: number) => {
    let end = transcriptHeight(node, geometry) - geometry.viewportHeight;
    const scale = geometry.deviceScale;
    if (scale !== undefined) {
      end = Math.fround(Math.floor(end * scale) / scale);
    }
    return Math.max(0, Math.min(top, Math.max(end, floor())));
  };
  Object.defineProperty(node, "clientHeight", {
    configurable: true,
    get: () => Math.round(geometry.viewportHeight),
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
  heights,
  historyPages,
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
  const [viewport, setViewport] = useState<HTMLDivElement | null>(null);
  const spacer = useRef<HTMLDivElement>(null);
  const attach = useCallback(
    (node: HTMLDivElement | null) => {
      if (node !== null) {
        installGeometry(node, geometry);
      }
      setViewport(node);
    },
    [geometry]
  );
  const follow = useLiveFollow({
    contentIds,
    front,
    historyPages,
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
  useImperativeHandle(control, () => follow, [follow]);
  return (
    <div data-testid={VIEWPORT_TESTID} key={viewportKey} ref={attach}>
      {}
      <div>
        {(renderedIds ?? contentIds).map((id) => {
          const height = heights[id];
          return (
            <div data-message-id={id} key={id}>
              {height === undefined ? null : <div data-height={height} />}
            </div>
          );
        })}
      </div>
      <div data-floor-spacer="" ref={spacer} />
      <ScrollBeforeRows pages={historyPages} replays={replayCount} see={follow.seeScroll} />
    </div>
  );
}

interface LiveFollowHarness {
  readonly atEnd: () => boolean;
  readonly count: () => number;
  readonly holdLine: () => () => void;
  readonly jumpToEnd: () => void;
  readonly landOn: (shown: HTMLElement) => void;
  readonly layout: (change: Partial<Geometry>) => void;
  readonly placed: () => boolean;
  readonly position: () => number;
  readonly reported: () => readonly (LivePlace | null)[];
  readonly resize: (target?: Element) => void;
  readonly scroll: (change?: Partial<Geometry>) => void;
  readonly stop: () => void;
  readonly update: (next: Partial<Props>) => void;
  readonly updateRendered: (ids: string[]) => Promise<void>;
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
  };
  const control: { current: LiveFollowControl | null } = { current: null };
  const places: (LivePlace | null)[] = [];
  const restoreRects = installRects(geometry);
  const restoreHitTest = installHitTest(geometry);
  const sizes = installResizeObserver();
  let props: Props = {
    contentIds,
    front: true,
    heights: {},
    historyPages: 0,
    initialPlace,
    ownSendCount: 0,
    places,
    renderedIds: null,
    replayCount: 0,
    storedPending,
    viewportKey: "first",
  };
  const view = render(<Harness {...props} control={control} geometry={geometry} />);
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
    holdLine: () => {
      const hold = read().holdLine;
      if (hold === undefined) throw new Error("the reader is not placed yet");
      return hold();
    },
    jumpToEnd: () => {
      act(() => {
        read().jumpToEnd();
      });
    },
    landOn: (shown) => {
      act(() => {
        read().landOn(shown);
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
      await tick(0);
    },
    viewport: () => element(),
  };
}

const SIX = ["a", "b", "c", "d", "e", "f"];

function offsetOf(live: LiveFollowHarness, id: string): number {
  const turn = live.viewport().querySelector(`[data-message-id="${id}"]`);
  if (turn === null) {
    throw new Error(`the harness draws no turn ${id}`);
  }
  return turn.getBoundingClientRect().top - live.viewport().getBoundingClientRect().top;
}

// If this test fails because it is brittle, delete it.
test.each([100, 0])(
  "a rendered shrink releases the old range and follows the new end %i",
  (end) => {
    const live = startHarness([...SIX]);

    try {
      live.layout({ extraHeight: end - 300 });
      expect(live.position()).toBe(300);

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

// If this test fails because it is brittle, delete it.
test("the live viewport keeps its position while a Send becomes stored", () => {
  const live = startHarness([...SIX]);
  const held = [...SIX, "send:k1"];

  try {
    live.layout({ extraHeight: 36 });
    live.update({ contentIds: held });
    const heldTop = live.position();
    expect(heldTop).toBe(436);

    live.layout({ extraHeight: 16 });
    live.update({ ownSendCount: 1 });
    expect(live.position()).toBe(heldTop);

    live.layout({ extraHeight: 0 });
    live.update({ contentIds: [...held] });
    expect(live.position()).toBe(heldTop);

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

// If this test fails because it is brittle, delete it.
test("a reader inside a long pending Send keeps their line in place when a row arrives above it", () => {
  const live = startHarness([...SIX, "send:k1"]);
  const sendSelector = '[data-message-id="send:k1"]';

  try {
    live.layout({ extraHeight: 300 });
    live.scroll({ scrollTop: 650 });
    expect(live.atEnd()).toBe(false);
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: -50 });
    const pending = live.viewport().querySelector(sendSelector);
    expect(pending).not.toBeNull();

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

// If this test fails because it is brittle, delete it.
test("a reader inside a long pending Send keeps their line when the row above it is drawn a commit later", async () => {
  jest.useFakeTimers();
  const live = startHarness([...SIX, "send:k1"]);

  try {
    live.layout({ extraHeight: 300 });
    live.scroll({ scrollTop: 650 });
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: -50 });

    const next = [...SIX, "g", "send:k1"];
    live.update({ contentIds: next, renderedIds: [...SIX, "send:k1"] });
    expect(live.position()).toBe(650);
    await live.updateRendered(next);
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

// If this test fails because it is brittle, delete it.
test("a reader inside a long pending Send keeps their line when a row above it changes its text", async () => {
  const live = startHarness([...SIX, "send:k1"]);

  try {
    const row = live.viewport().querySelector('[data-message-id="c"]');
    if (row === null) throw new Error("the harness draws no turn c");
    const text = document.createTextNode("writing…");
    row.append(text);
    await settle();
    live.layout({ extraHeight: 300 });
    live.scroll({ scrollTop: 650 });
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: -50 });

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

function drawnTurn(live: LiveFollowHarness, id: string): Element {
  const turn = live.viewport().querySelector(`[data-message-id="${id}"]`);
  if (turn === null) throw new Error(`the harness draws no turn ${id}`);
  return turn;
}

async function formatIn(live: LiveFollowHarness, grown: Record<string, number>, id: string) {
  drawnTurn(live, id).append(document.createElement("div"));
  live.layout({ grown });
  await settle();
}

test("a jump among parts that format after it lands keeps what is under the middle of the viewport where it landed", async () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 120 });
    expect(live.reported().at(-1)).toEqual({ id: "b", top: -20 });

    const release = live.holdLine();
    await formatIn(live, { b: 60 }, "b");
    expect(live.position()).toBe(180);
    expect(thePageLeftItThere(live.viewport())).toBe(true);
    expect(offsetOf(live, "c")).toBe(80);
    expect(live.reported().at(-1)).toEqual({ id: "b", top: -80 });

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
    const turn = drawnTurn(live, "c");
    const held = document.createElement("div");
    held.setAttribute("data-height", "60");
    const answer = document.createElement("div");
    answer.setAttribute("data-height", "40");
    turn.append(held, answer);
    await settle();
    live.scroll({ scrollTop: 90 });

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

    const taller = document.createElement("div");
    taller.setAttribute("data-height", "70");
    above.replaceWith(taller);
    await settle();
    expect(live.position()).toBe(150);
    expect(offsetOf(live, "c")).toBe(50);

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

test("a held line stays when the rows above it shrink so far that the scroll range ends above the reader", async () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 250 });
    expect(live.atEnd()).toBe(false);
    live.holdLine();
    live.layout({ grown: { a: -60, b: -60 } });
    expect(live.position()).toBe(180);
    live.resize();
    expect(live.position()).toBe(130);
    expect(offsetOf(live, "e")).toBe(150);
    live.scroll();
    expect(live.position()).toBe(130);
    expect(live.atEnd()).toBe(false);
  } finally {
    live.stop();
  }
});

test("a held line stays when the browser's cut of the scroll range arrives as a scroll event, before any size is reported", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 250 });
    live.holdLine();
    live.scroll({ grown: { a: -60, b: -60 } });
    expect(live.position()).toBe(130);
    expect(live.atEnd()).toBe(false);
    live.resize();
    expect(live.position()).toBe(130);
    expect(offsetOf(live, "e")).toBe(150);
  } finally {
    live.stop();
  }
});

test("a held line that the shorter thread cannot show at its place leaves the reader at the live end", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 290 });
    live.holdLine();
    live.layout({ grown: { f: -60 } });
    live.resize();
    expect(live.position()).toBe(240);
    expect(live.atEnd()).toBe(true);
  } finally {
    live.stop();
  }
});

test("a reader who scrolls up while a line is held is not taken back to it", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 250 });
    live.holdLine();
    live.layout({ scrollTop: 120 });
    live.resize();
    expect(live.position()).toBe(120);
  } finally {
    live.stop();
  }
});

test("a reader whose own wheel is moving the page reaches the live end, though a held line is above it and the thread became shorter", () => {
  const frames = heldFrames();
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 250 });
    live.holdLine();
    window.dispatchEvent(new Event("wheel"));
    live.scroll({ grown: { a: -60, b: -60 }, scrollTop: 180 });
    expect(live.position()).toBe(180);
    expect(live.atEnd()).toBe(true);
  } finally {
    live.stop();
    frames.restore();
  }
});

test("a reader who moves down to the live end while a line is held stays there", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 250 });
    live.holdLine();
    live.scroll({ scrollTop: 300 });
    expect(live.position()).toBe(300);
    expect(live.atEnd()).toBe(true);
  } finally {
    live.stop();
  }
});

test("a hold the top of the scroll range cuts short leaves the reader's line where they had it", async () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 30 });
    live.holdLine();
    await formatIn(live, { a: -60 }, "a");
    expect(live.position()).toBe(0);
    expect(offsetOf(live, "b")).toBe(40);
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
    const turn = drawnTurn(live, "c");
    const held = document.createElement("div");
    held.setAttribute("data-height", "60");
    const answer = document.createElement("div");
    answer.setAttribute("data-height", "40");
    turn.append(held, answer);
    await settle();
    live.scroll({ scrollTop: 130 });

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
    live.scroll({ scrollTop: 220 });
    await formatIn(live, { c: 50 }, "c");
    expect(live.position()).toBe(270);
    expect(offsetOf(live, "d")).toBe(80);
  } finally {
    live.stop();
  }
});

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

test("a press while parts format takes the line at what the reader pressed, so it stays put", async () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 120 });
    live.holdLine();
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
    drawnTurn(live, "f").dispatchEvent(new Event("keydown", { bubbles: true }));
    await formatIn(live, { b: 30, d: 30 }, "b");
    expect(live.position()).toBe(150);
    expect(offsetOf(live, "c")).toBe(80);
  } finally {
    live.stop();
  }
});

// If this test fails because it is brittle, delete it.
test("a resize that arrives before the reader's own scroll leaves that scroll theirs", () => {
  const live = startHarness([...SIX, "send:k1"]);

  try {
    live.layout({ extraHeight: 300 });
    live.scroll({ scrollTop: 650 });
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: -50 });

    live.layout({ scrollTop: 600 });
    live.resize();
    expect(live.position()).toBe(600);

    live.scroll();
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: 0 });
    live.update({ contentIds: [...SIX, "g", "send:k1"] });
    expect(live.position()).toBe(700);
    expect(offsetOf(live, "send:k1")).toBe(0);
  } finally {
    live.stop();
  }
});

// If this test fails because it is brittle, delete it.
test("the scroll event of the hook's own hold, arriving after a row above grew, leaves the reader's line theirs", () => {
  const live = startHarness([...SIX, "send:k1"]);

  try {
    live.layout({ extraHeight: 300 });
    live.scroll({ scrollTop: 650 });
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: -50 });

    live.update({ contentIds: [...SIX, "g", "send:k1"] });
    expect(live.position()).toBe(750);
    expect(offsetOf(live, "send:k1")).toBe(-50);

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

// If this test fails because it is brittle, delete it.
test.each(["scroll first", "resize first"] as const)(
  "a reader returning to an old keyboard placement short of the live end stops following: %s",
  (order) => {
    const live = startHarness([...SIX]);

    try {
      const viewport = live.viewport();
      live.layout({ viewportHeight: 250 });
      restoreKeyboardLiveEnd(viewport);
      expect(live.position()).toBe(350);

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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
test("a viewport-only resize to zero scroll range resumes following", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 100 });
    live.update({ contentIds: [...SIX, "g"] });
    expect(live.atEnd()).toBe(false);
    expect(live.count()).toBe(1);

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

// If this test fails because it is brittle, delete it.
test("a rebuild that restores the reader at the live end resumes following", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 150 });
    expect(live.atEnd()).toBe(false);

    live.update({ contentIds: ["a", "b", "c", "d"], replayCount: 1 });
    expect(live.position()).toBe(100);
    expect(live.atEnd()).toBe(true);
    expect(live.reported().at(-1)).toBeNull();
  } finally {
    live.stop();
  }
});

// If this test fails because it is brittle, delete it.
test("a rebuild that dropped the remembered turn goes to the live end", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 150 });
    expect(live.atEnd()).toBe(false);

    live.update({ contentIds: ["d", "e", "f", "g", "h", "i"], replayCount: 1 });

    expect(live.position()).toBe(300);
    expect(live.atEnd()).toBe(true);
    expect(live.count()).toBe(0);
  } finally {
    live.stop();
  }
});

// If this test fails because it is brittle, delete it.
test("a reader's scroll back after a shrink they did not cause still stops following", () => {
  const live = startHarness([...SIX]);

  try {
    live.layout({ extraHeight: -200 });
    live.resize();
    expect(live.atEnd()).toBe(true);
    expect(live.position()).toBe(100);

    live.scroll({ scrollTop: 0 });

    expect(live.atEnd()).toBe(false);
    expect(live.position()).toBe(0);
  } finally {
    live.stop();
  }
});

// If this test fails because it is brittle, delete it.
test("a replaced viewport element still answers the reader's scroll", () => {
  const live = startHarness([...SIX]);

  try {
    const oldViewport = live.viewport();
    live.update({ viewportKey: "second" });
    expect(live.position()).toBe(300);
    expect(live.atEnd()).toBe(true);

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

test("a line held while a rebuild waits for its turns stays in place once they are drawn", async () => {
  jest.useFakeTimers();
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 120 });
    live.update({ contentIds: [...SIX, "g"], renderedIds: [...SIX], replayCount: 1 });
    const release = live.holdLine();
    expect(offsetOf(live, "c")).toBe(80);
    live.layout({ grown: { b: 60 } });
    await live.updateRendered([...SIX, "g"]);

    expect(offsetOf(live, "c")).toBe(80);
    expect(live.position()).toBe(180);
    release();
  } finally {
    realClock();
    live.stop();
  }
});

// If this test fails because it is brittle, delete it.
test("a rebuild whose turns reach the DOM a commit later still finds the reader's turn gone", async () => {
  jest.useFakeTimers();
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 150 });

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

test.each([
  ["a history page", { historyPages: 1 }],
  ["a replay", { replayCount: 1 }],
])(
  "%s keeps the reader's turn where their last scroll put it, though the browser had not reported that scroll and a row above it changed before the new turns were drawn",
  async (_, change) => {
    jest.useFakeTimers();
    const live = startHarness([...SIX]);
    const filled = ["a", "b", "x", "y", "c", "d", "e", "f"];

    try {
      live.scroll({ scrollTop: 100 });
      live.layout({ scrollTop: 250 });
      expect(offsetOf(live, "c")).toBe(-50);

      live.update({ contentIds: filled, heights: { b: 24 }, renderedIds: [...SIX], ...change });
      await live.updateRendered(filled);

      expect(offsetOf(live, "c")).toBe(-50);
      expect(live.position()).toBe(374);
    } finally {
      realClock();
      live.stop();
    }
  }
);

test.each([
  ["rows above shrink", { grown: { a: -60, b: -60 } }, 180, ["x", ...SIX]],
  ["the view grows to the reader's place", { viewportHeight: 350 }, 250, [...SIX, "g"]],
  ["the view grows past the reader's place", { viewportHeight: 400 }, 200, [...SIX, "g"]],
])(
  "a history page or a replay keeps the reader's turn and does not follow the end when %s and so puts a reader who did not scroll at the end",
  (_cause, geometry, cut, contentIds) => {
    for (const change of [{ historyPages: 1 }, { replayCount: 1 }]) {
      const live = startHarness([...SIX]);

      try {
        live.scroll({ scrollTop: 250 });
        expect(offsetOf(live, "c")).toBe(-50);

        live.layout(geometry);
        expect(live.position()).toBe(cut);

        live.update({ contentIds, ...change });

        expect(offsetOf(live, "c")).toBe(-50);
        expect(live.atEnd()).toBe(false);
      } finally {
        live.stop();
      }
    }
  }
);

test("a view that wakes at a stored place reports the reader placed, and offers a line to hold, only once the replay has drawn their turn back where they left it", async () => {
  jest.useFakeTimers();
  const live = startHarness([], { id: "c", top: -10 });

  try {
    expect(live.placed()).toBe(false);
    expect(live.holdLine).toThrow("not placed yet");

    live.update({ contentIds: [...SIX], renderedIds: [], replayCount: 1 });
    expect(live.placed()).toBe(false);
    expect(live.holdLine).toThrow("not placed yet");

    await live.updateRendered([...SIX]);

    expect(offsetOf(live, "c")).toBe(-10);
    expect(live.placed()).toBe(true);
    live.holdLine()();
  } finally {
    realClock();
    live.stop();
  }
});

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

test("a line held before the view leaves the front is where the reader left it when the view comes back, though its own turn reflowed above it meanwhile", async () => {
  const live = startHarness([...SIX]);

  try {
    const parts = [400, 40, 400].map((height) => {
      const part = document.createElement("div");
      part.setAttribute("data-height", String(height));
      return part;
    });
    const [above, reading] = parts;
    drawnTurn(live, "c").append(...parts);
    await settle();
    live.scroll({ scrollTop: 460 });
    await settle();
    const place = () =>
      (reading?.getBoundingClientRect().top ?? 0) - live.viewport().getBoundingClientRect().top;
    const before = place();

    const release = live.holdLine();
    live.update({ front: false });
    above?.setAttribute("data-height", "520");
    act(() => live.resize());
    await settle();
    live.update({ front: true });
    await settle();
    release();
    await settle();
    expect(place()).toBe(before);
  } finally {
    live.stop();
  }
});

test("a line held before the view leaves the front, which the shorter thread can no longer show at its place, brings the reader back to the live end, which they then follow", async () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 240 });
    await settle();
    expect(live.atEnd()).toBe(false);
    const release = live.holdLine();
    live.update({ front: false });
    live.layout({ grown: { e: -60, f: -60 } });
    act(() => live.resize());
    await settle();
    live.update({ front: true });
    await settle();
    release();
    await settle();
    expect(live.atEnd()).toBe(true);
  } finally {
    live.stop();
  }
});

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

function partOf(live: LiveFollowHarness, id: string): HTMLElement {
  const part = live
    .viewport()
    .querySelector<HTMLElement>(`[data-message-id="${id}"] > [data-height]`);
  if (part === null) throw new Error(`the harness draws no part in turn ${id}`);
  return part;
}

test("a call that a find opens above the screen while the view follows the end is landed on whole, and stays there, unfollowed, as a row arrives", () => {
  const live = startHarness([...SIX]);

  try {
    expect(live.position()).toBe(300);
    live.update({ heights: { b: 250 } });
    const call = partOf(live, "b");
    live.landOn(call);
    expect(call.getBoundingClientRect().top).toBe(VIEWPORT_TOP);
    expect(live.atEnd()).toBe(false);

    live.update({ contentIds: [...SIX, "g"] });
    live.resize();
    expect(call.getBoundingClientRect().top).toBe(VIEWPORT_TOP);
    expect(live.atEnd()).toBe(false);
    expect(live.count()).toBe(1);
  } finally {
    live.stop();
  }
});

test("a call taller than the viewport that a find opens is landed on at its top", () => {
  const live = startHarness([...SIX]);

  try {
    live.update({ heights: { e: 700 } });
    const call = partOf(live, "e");
    live.landOn(call);
    expect(call.getBoundingClientRect().top).toBe(VIEWPORT_TOP);
    expect(live.atEnd()).toBe(false);
  } finally {
    live.stop();
  }
});

test("a find that opens the last call lands on it at the live end, and the view does not follow from there when its scroll is heard and a row arrives", () => {
  const live = startHarness([...SIX]);

  try {
    live.update({ heights: { f: 150 } });
    const call = partOf(live, "f");
    live.landOn(call);
    expect(live.position()).toBe(350);
    expect(call.getBoundingClientRect().bottom).toBe(VIEWPORT_TOP + VIEWPORT_HEIGHT);
    expect(live.atEnd()).toBe(false);

    live.scroll();
    live.update({ contentIds: [...SIX, "g"] });
    live.resize();
    expect(live.position()).toBe(350);
    expect(call.getBoundingClientRect().bottom).toBe(VIEWPORT_TOP + VIEWPORT_HEIGHT);
    expect(live.atEnd()).toBe(false);
  } finally {
    live.stop();
  }
});
