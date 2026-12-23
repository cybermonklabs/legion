import { expect, jest, spyOn, test } from "bun:test";
import { act, render } from "@testing-library/react";
import { type ReactNode, useCallback, useState } from "react";

import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { thePageLeftItThere } from "../doc/readers-place";
import type { LivePlace } from "./live-views";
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

interface Geometry {
  aboveHeight: number;
  deviceScale?: number;
  extraHeight: number;
  scrollTop: number;
  viewportHeight: number;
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

function transcriptHeight(node: HTMLElement, geometry: Geometry): number {
  return Math.max(
    0,
    node.querySelectorAll(TURN_SELECTOR).length * TURN_HEIGHT +
      geometry.aboveHeight +
      geometry.extraHeight
  );
}

function installGeometry(node: HTMLElement, geometry: Geometry): void {
  geometry.scrollTop = 0;
  const floor = () => Number.parseFloat(node.style.getPropertyValue(LIVE_SCROLL_FLOOR)) || 0;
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
    const index = [...viewport.querySelectorAll(TURN_SELECTOR)].indexOf(this);
    return index === -1
      ? box(0, 0)
      : box(
          VIEWPORT_TOP + geometry.aboveHeight + index * TURN_HEIGHT - viewport.scrollTop,
          TURN_HEIGHT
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
    const turns = [...viewport.querySelectorAll<HTMLElement>(TURN_SELECTOR)];
    const offset = y - VIEWPORT_TOP - geometry.aboveHeight + viewport.scrollTop;
    return turns[Math.floor(offset / TURN_HEIGHT)] ?? null;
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
    </div>
  );
}

interface LiveFollowHarness {
  readonly atEnd: () => boolean;
  readonly count: () => number;
  readonly jumpToEnd: () => void;
  readonly layout: (change: Partial<Geometry>) => void;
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
    jumpToEnd: () => {
      act(() => {
        read().jumpToEnd();
      });
    },
    layout,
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

test("a reader scrolled back keeps their turn in place when a row arrives above a pending Send", () => {
  const live = startHarness([...SIX, "send:k1"]);
  const sendSelector = '[data-message-id="send:k1"]';

  try {
    live.scroll({ scrollTop: 150 });
    expect(live.atEnd()).toBe(false);
    const pending = live.viewport().querySelector(sendSelector);
    expect(pending).not.toBeNull();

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

test("the count holds the ids the reader has not seen", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 100 });
    expect(live.atEnd()).toBe(false);
    expect(live.count()).toBe(0);

    live.update({ contentIds: [...SIX, "g"] });
    expect(live.count()).toBe(1);

    live.update({ contentIds: [...SIX, "g"] });
    expect(live.count()).toBe(1);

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

    live.update({ ownSendCount: 1 });
    expect(live.position()).toBe(300);
    expect(live.atEnd()).toBe(true);

    live.scroll({ scrollTop: 100 });
    expect(live.atEnd()).toBe(false);

    live.update({ ownSendCount: 2 });
    expect(live.position()).toBe(300);
    expect(live.atEnd()).toBe(true);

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
    live.scroll({ scrollTop: 150 });
    expect(live.atEnd()).toBe(false);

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
    expect(live.position()).toBe(300);
    expect(thePageLeftItThere(live.viewport())).toBe(true);

    live.scroll({ scrollTop: 100 });
    expect(thePageLeftItThere(live.viewport())).toBe(false);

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

    live.update({ contentIds: ["b", "c", "d", "e", "f", "g"], replayCount: 1 });

    expect(live.position()).toBe(50);
    expect(thePageLeftItThere(live.viewport())).toBe(true);
  } finally {
    live.stop();
  }
});

test("a view that wakes with a place starts on that turn, counting nothing new", () => {
  const live = startHarness([...SIX], { id: "c", top: -10 });

  try {
    expect(live.position()).toBe(210);
    expect(live.atEnd()).toBe(false);
    expect(live.count()).toBe(0);

    live.update({ contentIds: [...SIX, "g"] });
    expect(live.position()).toBe(210);
    expect(live.count()).toBe(1);
  } finally {
    live.stop();
  }
});

test("a view that wakes before its turns arrive still lands on the turn it was left on", async () => {
  jest.useFakeTimers();
  const live = startHarness([], { id: "c", top: -10 });

  try {
    live.resize(live.viewport());
    expect(live.atEnd()).toBe(false);
    expect(live.reported()).toEqual([]);

    live.update({ contentIds: [...SIX], renderedIds: [], replayCount: 1 });
    expect(live.atEnd()).toBe(false);

    await live.updateRendered([...SIX]);

    expect(live.position()).toBe(210);
    expect(live.atEnd()).toBe(false);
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

test("a view left behind the one in front keeps its place through the shell's own resize", () => {
  const live = startHarness([...SIX]);

  try {
    live.scroll({ scrollTop: 150 });
    expect(live.reported().at(-1)).toEqual({ id: "b", top: -50 });

    live.update({ front: false });
    live.scroll({ extraHeight: -400, scrollTop: 0 });
    live.resize();

    expect(live.reported().at(-1)).toEqual({ id: "b", top: -50 });
    expect(live.atEnd()).toBe(false);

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
