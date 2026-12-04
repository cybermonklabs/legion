import { expect, jest, spyOn, test } from "bun:test";
import { act, render } from "@testing-library/react";
import { type ReactNode, useCallback, useLayoutEffect, useState } from "react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { thePageLeftItThere } from "../doc/readers-place";
import type { LivePlace } from "./live-views";
import { type LiveFollowControl, useLiveFollow } from "./use-live-follow";

// happy-dom has no layout engine, no ResizeObserver and no hit testing, so the harness is the
// geometry: the viewport is `VIEWPORT_HEIGHT` tall with its top edge at `VIEWPORT_TOP` on the
// screen, every turn is `TURN_HEIGHT` tall, and the content is as tall as the turns it holds plus
// whatever a streaming turn or a collapsing fold has added (`extraHeight`). The layout helpers
// keep the browser's clamped position so later growth cannot undo it.
const TURN_HEIGHT = 100;
const TURN_SELECTOR = "[data-message-id]";
const VIEWPORT_HEIGHT = 300;
const VIEWPORT_TESTID = "live-viewport";
const VIEWPORT_TOP = 50;
const SEND_CONTROLS_HEIGHT = 36;

interface Geometry {
  /** Content beyond the rendered turns: the text a turn is streaming, or a fold collapsing when
   *  negative. */
  extraHeight: number;
  /** What the element stores, before a read clamps it. */
  scrollTop: number;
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
  /** Whether the pending Send controls have been removed. */
  sendStored: boolean;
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

function installGeometry(node: HTMLElement, geometry: Geometry): void {
  // Every element starts at the top of its content, so a node that replaces another carries
  // none of its position - which is the whole difficulty a replaced viewport makes.
  geometry.scrollTop = 0;
  const contentHeight = () =>
    node.querySelectorAll(TURN_SELECTOR).length * TURN_HEIGHT +
    geometry.extraHeight -
    (node.hasAttribute("data-send-stored") ? SEND_CONTROLS_HEIGHT : 0);
  Object.defineProperty(node, "clientHeight", { configurable: true, get: () => VIEWPORT_HEIGHT });
  Object.defineProperty(node, "scrollHeight", { configurable: true, get: contentHeight });
  Object.defineProperty(node, "scrollTop", {
    configurable: true,
    get: () => Math.max(0, Math.min(geometry.scrollTop, contentHeight() - VIEWPORT_HEIGHT)),
    set: (value: number) => {
      geometry.scrollTop = value;
    },
  });
}

function installRects(): () => void {
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const viewport = this.closest<HTMLElement>(`[data-testid="${VIEWPORT_TESTID}"]`);
    if (viewport === null) {
      return box(0, 0);
    }
    if (viewport === this) {
      return box(VIEWPORT_TOP, VIEWPORT_HEIGHT);
    }
    const index = [...viewport.querySelectorAll(TURN_SELECTOR)].indexOf(this);
    return index === -1
      ? box(0, 0)
      : box(VIEWPORT_TOP + index * TURN_HEIGHT - viewport.scrollTop, TURN_HEIGHT);
  });
  return () => spy.mockRestore();
}

/** The hit test the hook probes the reader's turn with, over the same geometry `installRects`
 *  draws: happy-dom answers every point with null, which would leave the hook its "nothing can
 *  be hit-tested" fallback and no row about where the reader actually is. */
function installHitTest(): () => void {
  const spy = spyOn(document, "elementFromPoint").mockImplementation((_x: number, y: number) => {
    const viewport = document.querySelector<HTMLElement>(`[data-testid="${VIEWPORT_TESTID}"]`);
    if (viewport === null || y < VIEWPORT_TOP || y > VIEWPORT_TOP + VIEWPORT_HEIGHT) {
      return null;
    }
    const turns = [...viewport.querySelectorAll<HTMLElement>(TURN_SELECTOR)];
    return turns[Math.floor((y - VIEWPORT_TOP + viewport.scrollTop) / TURN_HEIGHT)] ?? null;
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
  sendStored,
  storedPending,
  viewportKey,
}: Props & {
  control: { current: LiveFollowControl | null };
  geometry: Geometry;
}): ReactNode {
  // The element itself, held the way `AgentThread` holds it: a callback ref into state, so a
  // replaced node reaches the hook.
  const [viewport, setViewport] = useState<HTMLDivElement | null>(null);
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
    storedPending,
    viewport,
  });
  const { observeSendShrink } = control.current;
  useLayoutEffect(() => {
    if (sendStored && viewport !== null) {
      geometry.scrollTop = viewport.scrollTop;
      observeSendShrink();
    }
  }, [geometry, observeSendShrink, sendStored, viewport]);
  return (
    <div
      data-send-stored={sendStored ? "" : undefined}
      data-testid={VIEWPORT_TESTID}
      key={viewportKey}
      ref={attach}
    >
      {/* The content wrapper, whose height is the transcript's: the hook observes it too. */}
      <div>
        {(renderedIds ?? contentIds).map((id) => (
          <div data-message-id={id} key={id} />
        ))}
      </div>
    </div>
  );
}

interface LiveFollowHarness {
  /** Whether the hook reports the viewport following the live end. */
  readonly atEnd: () => boolean;
  readonly count: () => number;
  readonly jumpToEnd: () => void;
  /** A layout change, with the browser's clamp applied but no scroll event dispatched yet. */
  readonly layout: (change: Partial<Geometry>) => void;
  /** The reader's position, as the element reports it. */
  readonly position: () => number;
  /** Every place the hook has reported to the store, newest last. */
  readonly reported: () => readonly (LivePlace | null)[];
  /** A content or viewport resize the browser reports to the hook's observer. */
  readonly resize: () => void;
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
  const geometry: Geometry = { extraHeight: 0, scrollTop: 0 };
  const control: { current: LiveFollowControl | null } = { current: null };
  const places: (LivePlace | null)[] = [];
  const restoreRects = installRects();
  const restoreHitTest = installHitTest();
  const sizes = installResizeObserver();
  let props: Props = {
    contentIds,
    front: true,
    initialPlace,
    ownSendCount: 0,
    places,
    renderedIds: null,
    replayCount: 0,
    sendStored: false,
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
    jumpToEnd: () => {
      act(() => {
        read().jumpToEnd();
      });
    },
    layout,
    position: () => element().scrollTop,
    reported: () => places,
    resize: () => sizes.resize(),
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

test("the clamp that follows a shrink does not stop following", () => {
  const live = startHarness([...SIX]);

  try {
    // A fold collapses: 200 px of content goes, and the reader's position, which was the live
    // end, is past the end of what is left, so the browser clamps it. No reader acted, and the
    // clamp is the live end itself, so following survives it.
    live.scroll({ extraHeight: -200 });

    expect(live.atEnd()).toBe(true);
    expect(live.position()).toBe(100);

    live.resize();

    expect(live.position()).toBe(100);
    expect(live.atEnd()).toBe(true);
  } finally {
    live.stop();
  }
});

test.each(["without input", "after a wheel that did not scroll"] as const)(
  "a verified Send clamp followed by growth before its scroll event keeps following %s",
  (input) => {
    const live = startHarness([...SIX]);

    try {
      if (input === "after a wheel that did not scroll") {
        live.viewport().dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: 100 }));
      }
      live.update({ sendStored: true });
      expect(live.position()).toBe(264);

      // The layout commit saw the clamp at the end. By the time its scroll event fires,
      // there are 46 more pixels below it.
      live.scroll({ extraHeight: 46 });
      expect(live.position()).toBe(264);
      expect(live.atEnd()).toBe(true);

      live.resize();

      expect(live.position()).toBe(310);
      expect(live.atEnd()).toBe(true);
    } finally {
      live.stop();
    }
  }
);

test.each(["before scroll", "after scroll", "with resize before scroll"] as const)(
  "a programmatic scroll to an older turn stays put when growth arrives %s",
  (order) => {
    const live = startHarness([...SIX]);

    try {
      expect(live.atEnd()).toBe(true);
      // Same position as the clamp case, but no smaller bound was observed.
      live.viewport().scrollTop = 264;
      if (order !== "after scroll") live.layout({ extraHeight: 10 });
      if (order === "with resize before scroll") live.resize();
      live.scroll();
      if (order === "after scroll") live.layout({ extraHeight: 10 });
      live.resize();

      expect(live.position()).toBe(264);
      expect(live.atEnd()).toBe(false);
      expect(live.reported().at(-1)).toEqual({ id: "c", top: -64 });
    } finally {
      live.stop();
    }
  }
);

test("removing Send controls does not excuse a fall below the smaller bound", () => {
  const live = startHarness([...SIX]);

  try {
    live.viewport().scrollTop = 263.5;
    live.update({ sendStored: true });
    live.scroll({ extraHeight: 46 });
    live.resize();

    expect(live.position()).toBe(263.5);
    expect(live.atEnd()).toBe(false);
  } finally {
    live.stop();
  }
});

test("an unexplained subpixel fall after a verified clamp stops following", () => {
  const live = startHarness([...SIX]);

  try {
    live.update({ sendStored: true });
    expect(live.position()).toBe(264);
    live.scroll({ extraHeight: 46, scrollTop: 263.5 });
    live.resize();

    expect(live.position()).toBe(263.5);
    expect(live.atEnd()).toBe(false);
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
    expect(live.position()).toBe(100);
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

    // Storing that Send does not force the end again after the reader has scrolled away.
    live.scroll({ scrollTop: 100 });
    live.update({ sendStored: true });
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
    // The viewport widens, which makes the transcript shorter, and the clamp that follows is no
    // reader: the hook keeps following and stays at the live end.
    live.scroll({ extraHeight: -200 });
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
    live.update({ sendStored: true });
    live.scroll({ extraHeight: 36 });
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

test("a waking Send anchor waits for its stored row even after the live replay", async () => {
  jest.useFakeTimers();
  const place = { dispatchTurn: "dispatch:m1", id: "send:k1", top: -10 };
  const live = startHarness([], place, true);

  try {
    live.update({ contentIds: [...SIX], replayCount: 1 });
    live.scroll({ scrollTop: 300 });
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
