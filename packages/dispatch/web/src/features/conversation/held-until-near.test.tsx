import { expect, spyOn, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { memo, type ReactNode, useContext, useState } from "react";

import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { FIRST_CARDS, useNearCards } from "../../lib/near-cards";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { DEFERRED_TURN, useDeferredTurns } from "./deferred-turns";
import { HeldUntilNear } from "./held-until-near";

const cardDraws = new Map<string, number>();
let drawCost = 0;
let drawClock = 0;

function Hold({ id }: { id: string }): ReactNode {
  return <span data-testid={id}>{String(useContext(ReferenceReadsHeld))}</span>;
}

const Card = memo(function Card({ id }: { id: string }): ReactNode {
  cardDraws.set(id, (cardDraws.get(id) ?? 0) + 1);
  drawClock += drawCost;
  return (
    <li data-turn={id}>
      <Hold id={id} />
    </li>
  );
});

function List({
  ids,
  deferBodies = false,
  soon = [],
}: {
  ids: readonly string[];
  deferBodies?: boolean;
  soon?: readonly string[];
}): ReactNode {
  const [list, setList] = useState<HTMLElement | null>(null);
  const cards = useNearCards(list, { attribute: "data-turn", root: null, skip: DEFERRED_TURN });
  const deferred = useDeferredTurns(list, "data-turn");
  return (
    <ol ref={setList}>
      {ids.map((id, index) => (
        <HeldUntilNear
          cards={cards}
          deferrable={deferBodies}
          deferred={deferred}
          first={index < FIRST_CARDS}
          id={id}
          key={id}
          soon={soon.includes(id)}
        >
          {(drawn) =>
            drawn ? (
              <Card id={id} />
            ) : (
              <li data-turn={id} data-turn-deferred="">
                {id}
              </li>
            )
          }
        </HeldUntilNear>
      ))}
    </ol>
  );
}

function holds(id: string): string | null {
  return screen.getByTestId(id).textContent;
}

function card(id: string): Element {
  const element = document.querySelector(`[data-turn="${id}"]`);
  if (element === null) throw new Error(`no card ${id}`);
  return element;
}

const DRAWN = Array.from({ length: FIRST_CARDS + 2 }, (_, index) => `card-${index}`);

// If this test fails because it is brittle, delete it.
test("a card after the list's first holds its references' reads until it comes near the screen, then for good, and its flip draws the card no more", async () => {
  const control = installIntersectionObserver();
  cardDraws.clear();
  const view = render(<List ids={DRAWN} />);
  try {
    const last = `card-${FIRST_CARDS + 1}`;
    const next = `card-${FIRST_CARDS}`;
    expect(DRAWN.map(holds)).toEqual([
      ...DRAWN.slice(0, FIRST_CARDS).map(() => "false"),
      "true",
      "true",
    ]);
    await act(async () => {});
    expect(control.observed()).toEqual([card(next), card(last)]);

    act(() => control.show(card(next)));
    expect([holds(next), holds(last)]).toEqual(["false", "true"]);
    expect(cardDraws.get(next)).toBe(1);
    expect(control.observed()).toEqual([card(last)]);

    act(() => control.hide(card(next)));
    view.rerender(<List ids={["card-new", ...DRAWN]} />);
    expect([holds(`card-${FIRST_CARDS - 1}`), holds(next), holds(last)]).toEqual([
      "false",
      "false",
      "true",
    ]);
  } finally {
    view.unmount();
    control.restore();
  }
});

test("a deferred turn keeps its slot but mounts its body only on approach", async () => {
  const control = installIntersectionObserver();
  const view = render(<List ids={DRAWN} deferBodies />);
  try {
    const next = `card-${FIRST_CARDS}`;
    const last = `card-${FIRST_CARDS + 1}`;
    await act(async () => {});
    expect(screen.queryByTestId(next)).not.toBeInTheDocument();
    expect(card(next)).toBeInTheDocument();

    act(() => control.show(card(next)));
    const body = await screen.findByTestId(next);
    act(() => control.hide(card(next)));
    expect(screen.getByTestId(next)).toBe(body);
    expect(screen.queryByTestId(last)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    control.restore();
  }
});

test("deferred interactive bodies wait for the viewport, not the reference prefetch margin", async () => {
  const control = installIntersectionObserver();
  const Base = globalThis.IntersectionObserver;
  const subscriptions = new Map<Element, string[]>();
  globalThis.IntersectionObserver = class extends Base {
    constructor(
      callback: IntersectionObserverCallback,
      private readonly options?: IntersectionObserverInit
    ) {
      super(callback, options);
    }
    override observe(element: Element) {
      super.observe(element);
      subscriptions.set(element, [
        ...(subscriptions.get(element) ?? []),
        this.options?.rootMargin ?? "0px",
      ]);
    }
  };
  const view = render(<List ids={DRAWN} deferBodies />);
  try {
    await act(async () => {});
    const id = `card-${FIRST_CARDS}`;
    const deferred = card(id);
    expect(subscriptions.get(deferred)).toEqual(["0px"]);
    expect(screen.queryByTestId(id)).not.toBeInTheDocument();
    act(() => control.show(deferred));
    expect(await screen.findByTestId(id)).toBeInTheDocument();
  } finally {
    view.unmount();
    control.restore();
  }
});

test("a jump mounts newly near deferred bodies one frame budget at a time, at least one each frame", async () => {
  const control = installIntersectionObserver();
  const frames = new Map<number, FrameRequestCallback>();
  let nextFrame = 0;
  const request = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    frames.set(++nextFrame, callback);
    return nextFrame;
  });
  const cancel = spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
    frames.delete(id);
  });
  const clock = spyOn(performance, "now").mockImplementation(() => drawClock);
  const jumpedTo = Array.from({ length: 14 }, (_, index) => `jump-${index}`);
  const view = render(<List ids={[...DRAWN, ...jumpedTo]} deferBodies />);
  const mountedCount = () => jumpedTo.filter((id) => screen.queryByTestId(id) !== null).length;
  const runFrame = () => {
    const next = frames.entries().next().value;
    if (next === undefined) throw new Error("remaining cards did not schedule a frame");
    frames.delete(next[0]);
    const before = mountedCount();
    act(() => next[1](drawClock));
    return mountedCount() - before;
  };
  try {
    await act(async () => {});
    act(() => {
      for (const id of jumpedTo) control.show(card(id));
    });
    expect(mountedCount()).toBe(0);
    expect(frames.size).toBe(1);
    drawCost = 20;
    expect(runFrame()).toBe(1);
    expect(runFrame()).toBe(1);
    drawCost = 3;
    expect(runFrame()).toBe(3);
    for (let frameNumber = 0; mountedCount() < jumpedTo.length && frameNumber < 14; frameNumber++) {
      expect(runFrame()).toBeGreaterThan(0);
    }
    expect(mountedCount()).toBe(jumpedTo.length);
    expect(frames.size).toBe(0);
  } finally {
    drawCost = 0;
    view.unmount();
    clock.mockRestore();
    request.mockRestore();
    cancel.mockRestore();
    control.restore();
  }
});

test("turns queued to mount soon fill in over later frames within the budget, after a turn in the viewport", async () => {
  const control = installIntersectionObserver();
  const frames = new Map<number, FrameRequestCallback>();
  let nextFrame = 0;
  const request = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    frames.set(++nextFrame, callback);
    return nextFrame;
  });
  const cancel = spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
    frames.delete(id);
  });
  const clock = spyOn(performance, "now").mockImplementation(() => drawClock);
  const queued = ["soon-0", "soon-1", "soon-2"];
  const view = render(<List ids={[...DRAWN, ...queued, "seen"]} deferBodies soon={queued} />);
  const mounted = () => [...queued, "seen"].filter((id) => screen.queryByTestId(id) !== null);
  const runFrame = () => {
    const next = frames.entries().next().value;
    if (next === undefined) throw new Error("queued turns did not schedule a frame");
    frames.delete(next[0]);
    act(() => next[1](drawClock));
  };
  try {
    await act(async () => {});
    expect(mounted()).toEqual([]);
    expect(frames.size).toBe(1);
    act(() => control.show(card("seen")));
    drawCost = 20;
    runFrame();
    expect(mounted()).toEqual(["seen"]);
    runFrame();
    expect(mounted()).toEqual(["soon-0", "seen"]);
    drawCost = 3;
    runFrame();
    expect(mounted()).toEqual([...queued, "seen"]);
    expect(frames.size).toBe(0);
  } finally {
    drawCost = 0;
    view.unmount();
    clock.mockRestore();
    request.mockRestore();
    cancel.mockRestore();
    control.restore();
  }
});

test("a turn the soon queue draws off screen holds its references' reads until it comes near the screen", async () => {
  const control = installIntersectionObserver();
  const frames = new Map<number, FrameRequestCallback>();
  let nextFrame = 0;
  const request = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    frames.set(++nextFrame, callback);
    return nextFrame;
  });
  const cancel = spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
    frames.delete(id);
  });
  const view = render(<List ids={[...DRAWN, "soon-0"]} deferBodies soon={["soon-0"]} />);
  try {
    await act(async () => {});
    const next = frames.entries().next().value;
    if (next === undefined) throw new Error("the queued turn did not schedule a frame");
    frames.delete(next[0]);
    act(() => next[1](0));
    await act(async () => {});
    expect(holds("soon-0")).toBe("true");
    act(() => control.show(card("soon-0")));
    expect(holds("soon-0")).toBe("false");
  } finally {
    view.unmount();
    request.mockRestore();
    cancel.mockRestore();
    control.restore();
  }
});

test("upgrading a found turn keeps that turn at its previous viewport offset", async () => {
  const control = installIntersectionObserver();
  const id = `card-${FIRST_CARDS}`;
  let scrollTop = 0;
  let found = false;
  const scroll = spyOn(window, "scrollBy").mockImplementation(
    (x?: number | ScrollToOptions, y?: number) => {
      scrollTop += typeof x === "object" ? (x.top ?? 0) : (y ?? 0);
    }
  );
  const bounds = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const standInTop = found ? 220 : 2_000;
    return new DOMRect(
      0,
      (this.hasAttribute("data-turn-deferred") ? standInTop : 95) - scrollTop,
      440,
      60
    );
  });
  const view = render(<List ids={DRAWN} deferBodies />);
  const selection = window.getSelection();
  try {
    await act(async () => {});
    const slot = card(id);
    const range = document.createRange();
    range.selectNodeContents(slot);
    selection?.addRange(range);
    expect(selection?.toString()).toBe(id);
    found = true;
    const originalTop = slot.getBoundingClientRect().top;
    act(() => control.show(slot));
    await screen.findByTestId(id);
    expect(card(id).getBoundingClientRect().top).toBe(originalTop);
    expect(scroll).toHaveBeenCalledWith(0, -125);
  } finally {
    selection?.removeAllRanges();
    view.unmount();
    scroll.mockRestore();
    bounds.mockRestore();
    control.restore();
  }
});
