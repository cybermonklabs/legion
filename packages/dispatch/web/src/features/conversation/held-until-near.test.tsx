import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { memo, type ReactNode, useContext, useState } from "react";

import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { FIRST_CARDS, useNearCards } from "../../lib/near-cards";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { HeldUntilNear } from "./held-until-near";

const cardDraws = new Map<string, number>();

function Hold({ id }: { id: string }): ReactNode {
  return <span data-testid={id}>{String(useContext(ReferenceReadsHeld))}</span>;
}

const Card = memo(function Card({ id }: { id: string }): ReactNode {
  cardDraws.set(id, (cardDraws.get(id) ?? 0) + 1);
  return (
    <li data-turn={id}>
      <Hold id={id} />
    </li>
  );
});

function List({ ids }: { ids: readonly string[] }): ReactNode {
  const [list, setList] = useState<HTMLElement | null>(null);
  const cards = useNearCards(list, { attribute: "data-turn", root: null });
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
