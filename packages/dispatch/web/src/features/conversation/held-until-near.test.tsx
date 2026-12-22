import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { memo, type ReactNode, useContext, useLayoutEffect, useState } from "react";

import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { FIRST_CARDS, type NearCards, useNearCards } from "../../lib/near-cards";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { HeldUntilNear } from "./held-until-near";

/** How many times each card of a list below drew itself. */
const cardDraws = new Map<string, number>();

/** What a reference of a card reads: whether it holds its reads. */
function Hold({ id }: { id: string }): ReactNode {
  return <span data-testid={id}>{String(useContext(ReferenceReadsHeld))}</span>;
}

/** A card as the Conversation draws one: memoized, its `li` carrying its id in `data-turn`. */
const Card = memo(function Card({ id }: { id: string }): ReactNode {
  cardDraws.set(id, (cardDraws.get(id) ?? 0) + 1);
  return (
    <li data-turn={id}>
      <Hold id={id} />
    </li>
  );
});

/** A list of `ids`, each card wrapped as the Conversation wraps its cards, watched against the
 *  screen of `root`, the scroller it is drawn in, or the page's. */
function List({ ids, root }: { ids: readonly string[]; root?: Element }): ReactNode {
  const [list, setList] = useState<HTMLElement | null>(null);
  const cards = useNearCards(
    list,
    root === undefined ? undefined : { attribute: "data-turn", root }
  );
  return (
    <ol ref={setList}>
      {ids.map((id, index) => (
        <HeldUntilNear cards={cards} first={index < FIRST_CARDS} id={id} key={id}>
          <Card id={id} />
        </HeldUntilNear>
      ))}
    </ol>
  );
}

/** Whether the references of card `id` hold their reads, as they read it. */
function holds(id: string): string | null {
  return screen.getByTestId(id).textContent;
}

function card(id: string): Element {
  const element = document.querySelector(`[data-turn="${id}"]`);
  if (element === null) throw new Error(`no card ${id}`);
  return element;
}

/** The cards of a list: its first cards (`FIRST_CARDS`) and two after them. */
const DRAWN = Array.from({ length: FIRST_CARDS + 2 }, (_, index) => `card-${index}`);

// The list's first cards read as they are drawn; a card after them holds its references' reads
// until the browser reports it near the screen, and then for good - leaving the screen again, or
// cards drawn above it, hold nothing again. The card's flip draws its wrapper and the references
// under it, never the card itself.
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
    // The first cards are near for good, so only the cards after them are watched.
    await act(async () => {});
    expect(control.observed()).toEqual([card(next), card(last)]);

    act(() => control.show(card(next)));
    expect([holds(next), holds(last)]).toEqual(["false", "true"]);
    expect(cardDraws.get(next)).toBe(1);
    expect(control.observed()).toEqual([card(last)]);

    act(() => control.hide(card(next)));
    // A card drawn above the first ones moves the last of them past them: it holds nothing again.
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

// A browser that reports no intersections has nothing to say a card came near, so no card holds.
test("where the browser has no IntersectionObserver, no card holds its references' reads", () => {
  const original = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver = undefined as unknown as typeof IntersectionObserver;
  const view = render(<List ids={DRAWN} />);
  try {
    expect(DRAWN.map(holds)).toEqual(DRAWN.map(() => "false"));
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
test("a card the screen reports near between its render and its commit stops holding its reads", () => {
  const near = new Set<string>();
  const cards: NearCards = {
    keep: (id) => near.add(id),
    near: (id) => near.has(id),
    released: () => false,
    subscribe: () => () => {},
    watches: true,
  };
  const view = render(
    <>
      <InTheCommit
        run={() => {
          near.add("late");
        }}
      />
      <HeldUntilNear cards={cards} first={false} id="late">
        <Hold id="late" />
      </HeldUntilNear>
    </>
  );
  try {
    expect(holds("late")).toBe("false");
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
