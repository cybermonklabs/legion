import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { type ReactNode, useLayoutEffect, useState } from "react";

import { installIntersectionObserver } from "../__tests__/intersection-observer";
import { installResizeObserver } from "../__tests__/scroll-box";
import { FIRST_CARDS, type NearCards, useCardNear, useNearCards } from "./near-cards";

/** A card that says whether it counts as near, its `li` carrying its id in `data-turn`. */
function Card({ cards, first, id }: { cards: NearCards; first: boolean; id: string }): ReactNode {
  return (
    <li data-testid={id} data-turn={id}>
      {String(useCardNear(cards, id, first))}
    </li>
  );
}

/** A list of `ids` watched against the screen of `root`, the scroller it is drawn in, or the
 *  page's. */
function List({ ids, root = null }: { ids: readonly string[]; root?: Element | null }): ReactNode {
  const [list, setList] = useState<HTMLElement | null>(null);
  const cards = useNearCards(list, { attribute: "data-turn", root });
  return (
    <ol ref={setList}>
      {ids.map((id, index) => (
        <Card cards={cards} first={index < FIRST_CARDS} id={id} key={id} />
      ))}
    </ol>
  );
}

/** Whether card `id` counts as near, as it reads it. */
function near(id: string): string | null {
  return screen.getByTestId(id).textContent;
}

/** The cards of a list: its first cards (`FIRST_CARDS`) and two after them. */
const DRAWN = Array.from({ length: FIRST_CARDS + 2 }, (_, index) => `card-${index}`);

// A browser that reports no intersections has nothing to say a card came near, so every card is.
test("where the browser has no IntersectionObserver, every card counts as near", () => {
  const original = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver = undefined as unknown as typeof IntersectionObserver;
  const view = render(<List ids={DRAWN} />);
  try {
    expect(DRAWN.map(near)).toEqual(DRAWN.map(() => "true"));
  } finally {
    view.unmount();
    globalThis.IntersectionObserver = original;
  }
});

/** Runs `run` in the layout phase of the commit it is drawn in, before the siblings after it. */
function InTheCommit({ run }: { run: () => void }): null {
  useLayoutEffect(run, []);
  return null;
}

// A report can land after a card's render and before its commit's effects, as a sibling's layout
// effect does here: the card reads its nearness again then, rather than waiting for a report that
// has already been given.
test("a card the screen reports near between its render and its commit counts as near", () => {
  const nearIds = new Set<string>();
  const cards: NearCards = {
    keep: (id) => nearIds.add(id),
    near: (id) => nearIds.has(id),
    released: () => false,
    subscribe: () => () => {},
    watches: true,
  };
  const view = render(
    <>
      <InTheCommit
        run={() => {
          nearIds.add("late");
        }}
      />
      <Card cards={cards} first={false} id="late" />
    </>
  );
  try {
    expect(near("late")).toBe("true");
  } finally {
    view.unmount();
  }
});

// A percent root margin resolves against the root's width in some engines, even on its vertical
// edges, so a scroller's two screens are pixels of its height, read again as it changes.
test("a list in a scroller watches two of its heights above and below it, again as its height changes, and a list of the page's screen two screens", () => {
  const control = installIntersectionObserver();
  const resize = installResizeObserver();
  const Stub = globalThis.IntersectionObserver;
  const options: (IntersectionObserverInit | undefined)[] = [];
  globalThis.IntersectionObserver = class extends Stub {
    constructor(callback: IntersectionObserverCallback, init?: IntersectionObserverInit) {
      super(callback, init);
      options.push(init);
    }
  };
  const scroller = document.createElement("div");
  let height = 669;
  Object.defineProperty(scroller, "clientHeight", { get: () => height });
  document.body.append(scroller);
  try {
    const view = render(<List ids={DRAWN} root={scroller} />, { container: scroller });
    expect(options.at(-1)?.rootMargin).toBe("1338px 0px");
    expect(options.at(-1)?.root).toBe(scroller);
    height = 500;
    resize.resize(scroller);
    expect(options.at(-1)?.rootMargin).toBe("1000px 0px");

    view.rerender(<List ids={DRAWN} />);
    expect(options.at(-1)).toEqual({ root: null, rootMargin: "200% 0px" });
    expect(resize.live()).toBe(0);
    view.unmount();
  } finally {
    scroller.remove();
    control.restore();
    resize.restore();
  }
});
