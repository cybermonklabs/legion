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

const TURN_HEIGHT = 100;
const TURN_SELECTOR = "[data-message-id]";
const VIEWPORT_HEIGHT = 300;
const VIEWPORT_TESTID = "live-viewport";
const VIEWPORT_TOP = 50;
const VIEWPORT_WIDTH = 100;

interface Geometry {
  aboveHeight: number;
  deviceScale?: number;
  extraHeight: number;
  grown?: Readonly<Record<string, number>>;
  scrollTop: number;
  viewportHeight: number;
  viewportWidth: number;
}

interface Props {
  contentIds: string[];
  front: boolean;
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
      {}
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
  readonly atEnd: () => boolean;
  readonly count: () => number;
  readonly holdLine: (kind?: "swap") => () => void;
  readonly jumpToEnd: () => void;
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

test("a reader keeps their line when a held box above them is laid out ahead of them, in the task it is laid out in", async () => {
  const live = startHarness([...SIX, "send:k1"]);

  try {
    live.layout({ extraHeight: 300 });
    live.scroll({ scrollTop: 650 });
    expect(live.reported().at(-1)).toEqual({ id: "send:k1", top: -50 });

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
    expect(live.position()).toBe(210);
    expect(offsetOf(live, "b")).toBe(-110);
    expect(offsetOf(live, "c")).toBe(80);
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
    expect(live.position()).toBe(210);
    expect(offsetOf(live, "c")).toBe(80);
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

test("a block under the reader's line that shrinks during their wheel scroll while a hold is out keeps the line once that scroll ends, so it stays put as it grows back", async () => {
  const frames = heldFrames();
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 120 });
    live.holdLine();
    window.dispatchEvent(new Event("wheel"));
    live.scroll({ scrollTop: 130 });
    await formatIn(live, { c: -60 }, "c");
    frames.frame();
    frames.frame();
    frames.frame();
    await settle();
    expect(live.position()).toBe(130);
    expect(offsetOf(live, "c")).toBe(70);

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

const WORDS_LINE_PX = 20;
const UNBOXED = "data-unboxed";

function partTexts(part: Node): Text[] {
  const walk = document.createTreeWalker(part, NodeFilter.SHOW_TEXT);
  const texts: Text[] = [];
  for (let node = walk.nextNode(); node !== null; node = walk.nextNode()) {
    if (node instanceof Text) texts.push(node);
  }
  return texts;
}

function unboxed(text: Text): boolean {
  return text.parentElement?.closest(`[${UNBOXED}]`) != null;
}

/** A part draws its words a line for each line break of the words before them, whatever text
 *  nodes hold them; words with no box draw no line. */
function charTop(text: Text, offset: number): number {
  const part = text.parentElement?.closest(`[${TURN_PART_ATTRIBUTE}]`) ?? text.parentElement;
  if (part == null) throw new Error("the words stand in no part");
  let before = "";
  for (const each of partTexts(part)) {
    if (each === text) break;
    if (!unboxed(each)) before += each.data;
  }
  const breaks = `${before}${text.data.slice(0, offset)}`.split("\n").length - 1;
  return part.getBoundingClientRect().top + breaks * WORDS_LINE_PX;
}

function wordsBox(range: Range): DOMRect | undefined {
  const { endContainer, endOffset, startContainer, startOffset } = range;
  if (!(startContainer instanceof Text) || !(endContainer instanceof Text)) return undefined;
  if (unboxed(startContainer)) return undefined;
  const top = charTop(startContainer, startOffset);
  const bottom = charTop(endContainer, Math.max(0, endOffset - 1)) + WORDS_LINE_PX;
  return box(top, Math.max(WORDS_LINE_PX, bottom - top));
}

/** The boxes of a range of a part's words, as a browser answers them: happy-dom answers none. */
function installWords(): () => void {
  const rect = spyOn(Range.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Range
  ) {
    return wordsBox(this) ?? box(0, 0);
  });
  const rects = spyOn(Range.prototype, "getClientRects").mockImplementation(function (this: Range) {
    const drawn = wordsBox(this);
    return (drawn === undefined ? [] : [drawn]) as unknown as DOMRectList;
  });
  return () => {
    rect.mockRestore();
    rects.mockRestore();
  };
}

function partOf(index: number, height: number, words = ""): HTMLElement {
  const part = document.createElement("div");
  part.setAttribute(TURN_PART_ATTRIBUTE, String(index));
  part.setAttribute("data-height", String(height));
  if (words !== "") part.append(words);
  return part;
}

function wordTop(live: LiveFollowHarness, part: Element, word: string): number {
  const text = partTexts(part).find((each) => each.data.includes(word));
  if (text === undefined) throw new Error(`the part holds no ${word}`);
  const range = document.createRange();
  range.setStart(text, text.data.indexOf(word));
  return range.getBoundingClientRect().top - live.viewport().getBoundingClientRect().top;
}

const ANSWER_LINES = Array.from({ length: 20 }, (_, index) => `line ${index}`);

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

const ADDRESSED_LINES = ANSWER_LINES.map((line) => (line === "line 3" ? "line 3 LIN-4" : line));

const NAMED_LINES = ANSWER_LINES.map((line) =>
  line === "line 3" ? "line 3 Picking the transport" : line
);

function swappedC(lines: readonly string[] = ANSWER_LINES): HTMLElement {
  const full = document.createElement("div");
  full.setAttribute("data-message-id", "c");
  full.append(partOf(0, 100), partOf(1, 800, lines.join("\n\n")));
  return full;
}

test.each([
  {
    full: ANSWER_LINES,
    held: ANSWER_LINES,
    name: "its full form draws the words above them as its held form does",
    skipped: false,
  },
  {
    full: ANSWER_LINES,
    held: ANSWER_LINES,
    name: "the browser skips its contents as it comes on screen, so a hit test lands on its own box",
    skipped: true,
  },
  {
    full: NAMED_LINES,
    held: ADDRESSED_LINES,
    name: "its full form draws a name above them where its held form draws the address",
    skipped: false,
  },
])(
  "a turn that swaps while the reading line the reader scrolled to stands deep in one of its tall parts keeps the words at that line where they stood: $name",
  async ({ full: fullLines, held: heldLines, skipped }) => {
    const frames = heldFrames();
    const restoreWords = installWords();
    const live = startHarness([...SIX]);

    try {
      const held = drawnTurn(live, "c");
      held.append(partOf(0, 60), partOf(1, 400, heldLines.join("\n")));
      await settle();
      await wheelTo(live, frames, 405);
      expect(wordTop(live, held.children[1], "line 12")).toBe(95);
      if (skipped) held.setAttribute("data-skipped", "");

      live.holdLine("swap");
      const full = swappedC(fullLines);
      held.replaceWith(full);
      await settle();
      expect(wordTop(live, full.children[1], "line 12")).toBe(95);
    } finally {
      live.stop();
      restoreWords();
      frames.restore();
    }
  }
);

test("a turn that swaps after a jump none of the reader's inputs made, as a link or a find, keeps the top of the turn at the top of the screen where the jump put it", async () => {
  const restoreWords = installWords();
  const live = startHarness([...SIX]);

  try {
    const held = drawnTurn(live, "c");
    held.append(partOf(0, 60), partOf(1, 400, ANSWER_LINES.join("\n")));
    await settle();
    live.scroll({ scrollTop: 405 });
    expect(offsetOf(live, "c")).toBe(-205);

    live.holdLine("swap");
    held.replaceWith(swappedC());
    await settle();
    expect(offsetOf(live, "c")).toBe(-205);
  } finally {
    live.stop();
    restoreWords();
  }
});

/** Turn `id` in its full form, one part `height` px tall, holding `words`. */
function fullTurn(id: string, height: number, words = ""): HTMLElement {
  const full = document.createElement("div");
  full.setAttribute("data-message-id", id);
  full.append(partOf(0, height, words));
  return full;
}

test("a jump that puts a short turn at the top of the screen, as a link does, keeps that turn's top where the jump put it as it swaps taller, not the turn under the reading line", async () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 200 });
    expect(offsetOf(live, "c")).toBe(0);

    live.holdLine("swap");
    drawnTurn(live, "c").replaceWith(fullTurn("c", 160));
    await settle();
    expect(offsetOf(live, "c")).toBe(0);
  } finally {
    live.stop();
  }
});

/** Selects `length` letters of `words` from `at`, as a page's own search does, and says so. */
function select(words: Text, at: number, length: number): void {
  getSelection()?.setBaseAndExtent(words, at, words, at + length);
  document.dispatchEvent(new Event("selectionchange"));
}

test("a jump that selects a match in a short turn below the reading line keeps that turn's top where the jump put it as the turns around it swap taller", async () => {
  const live = startHarness([...SIX]);

  try {
    const match = document.createTextNode("the match");
    drawnTurn(live, "d").append(match);
    select(match, 0, 3);
    live.scroll({ scrollTop: 120 });
    expect(offsetOf(live, "d")).toBe(180);

    live.holdLine("swap");
    drawnTurn(live, "c").replaceWith(fullTurn("c", 160));
    drawnTurn(live, "d").replaceWith(fullTurn("d", 160, "the match"));
    await settle();
    expect(offsetOf(live, "d")).toBe(180);
  } finally {
    getSelection()?.removeAllRanges();
    live.stop();
  }
});

test("a jump that selects a match in a turn below the top of the screen keeps that turn where the jump put it as a turn above it grows with no hold out, as a held box laid out ahead does", async () => {
  const live = startHarness([...SIX]);

  try {
    const match = document.createTextNode("the match");
    drawnTurn(live, "d").append(match);
    select(match, 0, 3);
    live.scroll({ scrollTop: 120 });
    expect(offsetOf(live, "d")).toBe(180);

    await formatIn(live, { c: 60 }, "c");
    expect(offsetOf(live, "d")).toBe(180);
  } finally {
    getSelection()?.removeAllRanges();
    live.stop();
  }
});

test("a jump that brings a turn to the middle of the screen and selects nothing, as the browser's find does, keeps that turn where it put it as the turn above it swaps taller", async () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 230 });
    expect(offsetOf(live, "d")).toBe(70);

    live.holdLine("swap");
    drawnTurn(live, "c").replaceWith(fullTurn("c", 160));
    await settle();
    expect(offsetOf(live, "d")).toBe(70);
  } finally {
    live.stop();
  }
});

test("a caret left in a turn before the reader's last scroll names no jump's target: a link that puts a turn at the top of the screen, with the caret's turn still on it, keeps that turn's top where it put it as it swaps taller", async () => {
  const frames = heldFrames();
  const live = startHarness([...SIX]);

  try {
    const words = document.createTextNode("the caret");
    drawnTurn(live, "d").append(words);
    select(words, 4, 0);
    await wheelTo(live, frames, 50);
    live.scroll({ scrollTop: 200 });
    expect(offsetOf(live, "c")).toBe(0);

    live.holdLine("swap");
    drawnTurn(live, "c").replaceWith(fullTurn("c", 160));
    await settle();
    expect(offsetOf(live, "c")).toBe(0);
  } finally {
    getSelection()?.removeAllRanges();
    live.stop();
    frames.restore();
  }
});

test("a link followed with Enter is a jump as a clicked one is: the turn it puts at the top of the screen keeps its top as it swaps taller", async () => {
  const frames = heldFrames();
  const live = startHarness([...SIX]);

  try {
    const link = document.createElement("a");
    link.href = "#c";
    drawnTurn(live, "a").append(link);
    link.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Enter" }));
    link.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    live.scroll({ scrollTop: 200 });
    expect(offsetOf(live, "c")).toBe(0);

    live.holdLine("swap");
    drawnTurn(live, "c").replaceWith(fullTurn("c", 160));
    await settle();
    frames.frame();
    frames.frame();
    frames.frame();
    await settle();
    expect(offsetOf(live, "c")).toBe(0);
  } finally {
    live.stop();
    frames.restore();
  }
});

test("Enter on a link whose own turn stays on the screen is a jump to the link's target, not to the focus left on the link: the target's turn keeps its place as it swaps taller", async () => {
  const frames = heldFrames();
  const live = startHarness([...SIX]);

  try {
    const target = partOf(1, 100);
    target.id = "in-c";
    drawnTurn(live, "c").append(partOf(0, 60), target);
    const link = document.createElement("a");
    link.href = "#in-c";
    link.setAttribute("data-height", "20");
    drawnTurn(live, "d").append(link);
    link.focus();
    link.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Enter" }));
    link.click();
    // The browser's hashchange runs before the frame the link's scroll lands in; happy-dom's a
    // task later.
    window.dispatchEvent(new HashChangeEvent("hashchange"));
    live.scroll({ scrollTop: 260 });
    expect(offsetOf(live, "c")).toBe(-60);

    live.holdLine("swap");
    drawnTurn(live, "c").replaceWith(fullTurn("c", 220));
    await settle();
    frames.frame();
    frames.frame();
    frames.frame();
    await settle();
    expect(offsetOf(live, "c")).toBe(-60);
  } finally {
    live.stop();
    frames.restore();
    location.hash = "";
  }
});

const FIGURE = Array.from({ length: 100 }, (_, index) => `node${index}`).join(" ");

/** `lines` as a part's words, a figure's source with no box standing after the line `boxless`. */
function wordsOf(lines: readonly string[], gap: string, boxless?: number): Node[] {
  if (boxless === undefined) return [document.createTextNode(lines.join(gap))];
  const figure = document.createElement("span");
  figure.setAttribute(UNBOXED, "");
  figure.append(FIGURE);
  return [
    document.createTextNode(`${lines.slice(0, boxless).join(gap)}${gap}`),
    figure,
    document.createTextNode(lines.slice(boxless).join(gap)),
  ];
}

test.each([
  {
    formatted: () => wordsOf(ANSWER_LINES, "\n\n"),
    name: "its formatted words hold the letters its plain words do",
    plain: () => wordsOf(ANSWER_LINES, "\n"),
  },
  {
    formatted: () => wordsOf(NAMED_LINES, "\n\n"),
    name: "a name is drawn above the line where its plain words show the address",
    plain: () => wordsOf(ADDRESSED_LINES, "\n"),
  },
  {
    formatted: () => wordsOf(ANSWER_LINES, "\n\n", 16),
    name: "words below the line hold letters with no box, as a figure's source in a closed details does",
    plain: () => wordsOf(ANSWER_LINES, "\n", 16),
  },
])(
  "a part whose words format taller above the reader's line while a hold is out keeps the words at that line where they stood: $name",
  async ({ formatted, plain }) => {
    const restoreWords = installWords();
    const live = startHarness([...SIX]);

    try {
      const answer = partOf(1, 400);
      answer.append(...plain());
      drawnTurn(live, "c").append(partOf(0, 60), answer);
      await settle();
      live.scroll({ scrollTop: 405 });
      live.holdLine();
      expect(wordTop(live, answer, "line 14")).toBe(135);

      answer.setAttribute("data-height", "800");
      answer.replaceChildren(...formatted());
      await settle();
      expect(wordTop(live, answer, "line 14")).toBe(135);
    } finally {
      live.stop();
      restoreWords();
    }
  }
);

test("a part whose words format taller above the reader's line, where the line runs through a reference whose name replaces its address, keeps the name where the address stood", async () => {
  const restoreWords = installWords();
  const live = startHarness([...SIX]);
  const at = (reference: string) =>
    ANSWER_LINES.map((line) => (line === "line 14" ? reference : line));

  try {
    const answer = partOf(1, 400);
    answer.append(...wordsOf(at("LIN-4"), "\n"));
    drawnTurn(live, "c").append(partOf(0, 60), answer);
    await settle();
    live.scroll({ scrollTop: 405 });
    live.holdLine();
    expect(wordTop(live, answer, "LIN-4")).toBe(135);

    answer.setAttribute("data-height", "800");
    answer.replaceChildren(...wordsOf(at("Picking the transport"), "\n\n"));
    await settle();
    expect(wordTop(live, answer, "Picking")).toBe(135);
    expect(live.viewport().getAttribute("data-held-by")).toBe("words");
  } finally {
    live.stop();
    restoreWords();
  }
});

test("a turn that swaps while the reading line the reader scrolled to runs through a reference whose name its full form draws where its held form drew the address keeps the name where the address stood, by the words at the line", async () => {
  const frames = heldFrames();
  const restoreWords = installWords();
  const live = startHarness([...SIX]);
  const at = (reference: string) =>
    ANSWER_LINES.map((line) => (line === "line 12" ? reference : line));

  try {
    const held = drawnTurn(live, "c");
    held.append(partOf(0, 60), partOf(1, 400, at("LIN-4").join("\n")));
    await settle();
    await wheelTo(live, frames, 405);
    expect(wordTop(live, held.children[1], "LIN-4")).toBe(95);

    live.holdLine("swap");
    const full = swappedC(at("Picking the transport"));
    held.replaceWith(full);
    await settle();
    expect(wordTop(live, full.children[1], "Picking")).toBe(95);
    expect(live.viewport().getAttribute("data-held-by")).toBe("words");
  } finally {
    live.stop();
    restoreWords();
    frames.restore();
  }
});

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

function topOf(live: LiveFollowHarness, block: Element): number {
  return block.getBoundingClientRect().top - live.viewport().getBoundingClientRect().top;
}

function widen(
  live: LiveFollowHarness,
  width: number,
  heights: ReadonlyMap<HTMLElement, number>
): void {
  for (const [block, height] of heights) block.setAttribute("data-height", String(height));
  live.layout({ viewportWidth: width });
  live.resize();
}

test("a change of the thread's width, and a second one after it, holds the paragraph at the reading line where it stood as the paragraphs above it rewrap", async () => {
  const live = startHarness([...SIX]);

  try {
    const [first, second] = blocksIn(live, "c", [80, 80, 80]);
    await settle();
    live.scroll({ scrollTop: 230 });

    widen(live, 150, new Map([[first, 50]]));
    expect(live.position()).toBe(200);
    expect(topOf(live, second)).toBe(50);
    expect(live.reported().at(-1)).toEqual({ id: "c", top: 0 });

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
    const [first, second] = blocksIn(live, "c", [80, 80, 80]);
    await settle();
    live.scroll({ scrollTop: 230 });
    live.holdLine();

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

    first.setAttribute("data-height", "140");
    live.layout({});
    live.resize();
    expect(live.position()).toBe(230);
    expect(topOf(live, second)).toBe(110);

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
    const [first, second] = blocksIn(live, "e", [80, 80, 80]);
    await settle();
    live.scroll({ scrollTop: 430 });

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

// If this test fails because it is brittle, delete it.
test("a view that wakes at a stored place reports the reader placed only once the replay has drawn their turn back where they left it", async () => {
  jest.useFakeTimers();
  const live = startHarness([], { id: "c", top: -10 });

  try {
    expect(live.placed()).toBe(false);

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
